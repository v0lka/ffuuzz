package engine

import (
	"encoding/json"
	"math"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
)

// Verify real control bodies through campaign detection, disk and reproduction.
func TestBaselineStatisticsArtifactAndFreshReproduction(t *testing.T) {
	var fixed atomic.Bool
	var requests, controls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "text/plain")
		if r.Header.Get("X-Probe") == "mutated" {
			if !fixed.Load() {
				w.WriteHeader(http.StatusForbidden)
			}
			_, _ = w.Write([]byte(strings.Repeat("x", 200)))
			return
		}
		n := controls.Add(1)
		_, _ = w.Write([]byte(strings.Repeat("x", 10+int((n-1)%3)*10)))
	}))
	defer server.Close()

	// Select an applicable deterministic mutation without sending search traffic.
	dictionary := mutate.NewDictionary()
	dictionary.AddGlobal("X-Probe", []string{"mutated"})
	pipeline := mutate.NewPipeline(model.MutationConfig{Headers: true, Header: []string{"dict_substitute"}, Intensity: 1}, mutate.PipelineResources{Dictionary: dictionary})
	exchange := model.Exchange{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/target", Headers: map[string][]string{"X-Probe": {"original"}}}}
	var seed int64
	for ; seed < 1000; seed++ {
		candidate := pipeline.Mutate(model.CloneExchange(exchange), rand.New(rand.NewSource(seed)), 1)
		if candidate.Exchange.Request.Headers["X-Probe"][0] == "mutated" {
			break
		}
	}
	if seed == 1000 {
		t.Fatal("no applicable mutation seed")
	}
	session := model.RecordingSession{ID: "statistics-seed", Entries: []model.Exchange{exchange}}
	cfg := model.AnomalyConfig{DetectStatusCodeChanges: true}
	run := runHTTPAcceptance(t, server.URL, session, pipeline, nil, cfg, seed, false)
	if len(run.findings) != 1 || run.stats.RequestsSent != requests.Load() {
		t.Fatal("campaign or request accounting changed", run.stats, requests.Load())
	}
	finding := run.findings[0]
	statistics := finding.Details.Statistics
	if run.status[finding.ID] != model.FindingConfirmed || statistics == nil || statistics.SampleCount != 3 || statistics.ObservedStatus != 403 || statistics.StatusFraction != 0 {
		t.Fatalf("missing live comparison: status=%s statistics=%+v", run.status[finding.ID], statistics)
	}
	size := statistics.ResponseSize
	if size.Observed != 200 || size.Baseline.Mean != 20 || *size.Baseline.P90 != 30 || *size.Baseline.P99 != 30 || size.ZScore == nil || math.Abs(*size.ZScore-180/math.Sqrt(200.0/3)) > 1e-9 {
		t.Fatalf("candidate contaminated the control profile: %+v", size)
	}
	if !reflect.DeepEqual(statistics.StatusDistribution, []model.BaselineStatusFrequency{{StatusCode: 200, Count: 3}}) {
		t.Fatal(statistics.StatusDistribution)
	}

	// JSON round trips must retain scores and measured zero-valued quantiles.
	artifact := run.artifacts[finding.ID]
	data, err := os.ReadFile(filepath.Join(run.dir, artifact.FilePath))
	if err != nil {
		t.Fatal(err)
	}
	var payload model.ArtifactPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.FailureCriterion.FormalDetails == nil || !reflect.DeepEqual(payload.FailureCriterion.FormalDetails.Statistics, statistics) {
		t.Fatal("artifact lost control statistics")
	}
	if httpAcceptanceReproduce(t, run, finding) != string(model.ReproduceConfirmed) {
		t.Fatal("extended artifact failed to reproduce")
	}
	// Saved scores never override fresh controls after the target is corrected.
	fixed.Store(true)
	if httpAcceptanceReproduce(t, run, finding) != string(model.ReproduceNotReproduced) {
		t.Fatal("historical statistics overrode a corrected target")
	}
	if !reflect.DeepEqual(session.Entries[0], exchange) {
		t.Fatal("statistics changed the source recording")
	}
}
