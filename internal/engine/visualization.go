package engine

import (
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
)

// A campaign retains bounded aggregates rather than request/response contents.
type visualizationTracker struct {
	mu        sync.Mutex
	data      model.CampaignVisualization
	endpoints map[string]*model.EndpointCoverage
	statuses  [600]int64
}

// Reject oversized identities instead of merging distinct paths by truncation.
func visualizationKey(method, path string) (string, string, bool) {
	path = strings.SplitN(strings.SplitN(path, "?", 2)[0], "#", 2)[0]
	method = strings.ToUpper(method)
	if len(method) > 32 || len(path) > 512 || !utf8.ValidString(path) || strings.IndexFunc(method+path, unicode.IsControl) >= 0 {
		return "", "", false
	}
	if method == "" || !strings.HasPrefix(path, "/") {
		return "", "", false
	}
	path = endpoint.NormalizePath(path)
	if len(path) > 512 {
		return "", "", false
	}
	return method, path, true
}

func newVisualizationTracker(index []model.RecordingSession, now time.Time) *visualizationTracker {
	v := &visualizationTracker{data: model.CampaignVisualization{Version: 1, Available: true, RunStartedAt: now.UTC(), UpdatedAt: now.UTC()}, endpoints: make(map[string]*model.EndpointCoverage)}
	// Fixed non-overlapping bins avoid an unbounded latency sample reservoir.
	for _, bound := range []int64{10, 50, 100, 250, 500, 1000, 5000} {
		v.data.Latency = append(v.data.Latency, model.LatencyBucket{UpperBoundMs: &bound})
	}
	labels := []string{"0–10 ms", "10–50 ms", "50–100 ms", "100–250 ms", "250–500 ms", "500–1000 ms", "1000–5000 ms", ">5000 ms"}
	v.data.Latency = append(v.data.Latency, model.LatencyBucket{})
	for i := range v.data.Latency {
		v.data.Latency[i].Label = labels[i]
	}
	// Seed endpoints start at zero; importing a seed never claims tested coverage.
	for _, session := range index {
		for _, ex := range session.Entries {
			v.endpointLocked(ex.Request.Method, ex.Request.Path)
		}
	}
	v.sample(now)
	return v
}

func (v *visualizationTracker) endpointLocked(method, path string) *model.EndpointCoverage {
	method, path, ok := visualizationKey(method, path)
	if !ok {
		v.data.EndpointsTruncated = true
		return nil
	}
	key := method + "|" + path
	if item := v.endpoints[key]; item != nil {
		return item
	}
	if len(v.endpoints) >= model.MaxVisualizationEndpoints {
		v.data.EndpointsTruncated = true
		return nil
	}
	item := &model.EndpointCoverage{Method: method, Path: path}
	v.endpoints[key] = item
	return item
}

func (v *visualizationTracker) exchange(original model.Exchange, result replayer.ExchangeResult, mutated bool) {
	if !result.RequestSent {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	v.data.RequestsSent++
	item := v.endpointLocked(original.Request.Method, original.Request.Path)
	if item != nil {
		item.RequestsSent++
		if mutated {
			item.MutationsApplied++
		}
	}
	if result.Err != nil {
		v.data.RequestErrors++
		if item != nil {
			item.Errors++
		}
	}
	if result.StatusCode >= 100 && result.StatusCode < 600 {
		v.statuses[result.StatusCode]++
	}
	// Header status remains observable even when the subsequent body read fails.
	// Latency histograms retain only complete reads, including HTTP error responses.
	if result.Err != nil || result.BodyTruncated || result.StatusCode < 100 || result.StatusCode >= 600 || result.DurationMs < 0 {
		return
	}
	v.data.LatencySamples++
	v.data.LatencySumMs += result.DurationMs
	for i := range v.data.Latency {
		bound := v.data.Latency[i].UpperBoundMs
		if bound == nil || result.DurationMs <= *bound {
			v.data.Latency[i].Count++
			break
		}
	}
}

func (v *visualizationTracker) finding(method, path string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.data.FindingsTotal++
	if item := v.endpointLocked(method, path); item != nil {
		item.Findings++
	}
}

func (v *visualizationTracker) test() { v.mu.Lock(); v.data.TestsTotal++; v.mu.Unlock() }

func (v *visualizationTracker) sample(now time.Time) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now = now.UTC()
	p := model.CampaignTimePoint{At: now, TestsTotal: v.data.TestsTotal, FindingsTotal: v.data.FindingsTotal, RequestsSent: v.data.RequestsSent}
	// The initial point has no measured interval; later rates include idle time.
	if n := len(v.data.Points); n > 0 {
		previous := v.data.Points[n-1]
		if !now.After(previous.At) {
			return
		}
		p.IntervalSeconds = now.Sub(previous.At).Seconds()
		p.TestsPerSec = float64(p.TestsTotal-previous.TestsTotal) / p.IntervalSeconds
		p.FindingsPerSec = float64(p.FindingsTotal-previous.FindingsTotal) / p.IntervalSeconds
	}
	v.data.UpdatedAt = now
	// Evict history without discarding cumulative counts or inventing older samples.
	if len(v.data.Points) == model.MaxVisualizationPoints {
		copy(v.data.Points, v.data.Points[1:])
		v.data.Points = v.data.Points[:len(v.data.Points)-1]
		v.data.HistoryTruncated = true
	}
	v.data.Points = append(v.data.Points, p)
}

func (v *visualizationTracker) snapshot() *model.CampaignVisualization {
	v.mu.Lock()
	defer v.mu.Unlock()
	out := v.data
	out.Points = append([]model.CampaignTimePoint{}, v.data.Points...)
	out.Latency = append([]model.LatencyBucket{}, v.data.Latency...)
	for i := range out.Latency {
		if bound := out.Latency[i].UpperBoundMs; bound != nil {
			value := *bound
			out.Latency[i].UpperBoundMs = &value
		}
	}
	out.Endpoints = make([]model.EndpointCoverage, 0, len(v.endpoints))
	for _, item := range v.endpoints {
		out.Endpoints = append(out.Endpoints, *item)
	}
	sort.Slice(out.Endpoints, func(i, j int) bool {
		a, b := out.Endpoints[i], out.Endpoints[j]
		return a.Method+"|"+a.Path < b.Method+"|"+b.Path
	})
	out.StatusCodes = []model.StatusCount{}
	for status, count := range v.statuses {
		if count > 0 {
			out.StatusCodes = append(out.StatusCodes, model.StatusCount{Status: status, Count: count})
		}
	}
	return &out
}

// The tracker remains writable until all accepted finding metadata is settled.
func (t *executionTracker) beginVisualization(index []model.RecordingSession, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.visualization = newVisualizationTracker(index, now)
}

func (t *executionTracker) visual() *visualizationTracker {
	if t == nil {
		return nil
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.visualization
}

func (t *executionTracker) sampleVisualization(now time.Time) {
	if v := t.visual(); v != nil {
		v.sample(now)
	}
}

func (t *executionTracker) freezeVisualization(now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.visualization != nil {
		// Manual reproductions can reuse the traffic registry without extending this run.
		t.visualization.sample(now)
		t.stats.Visualization = t.visualization.snapshot()
		t.visualization = nil
	}
}
