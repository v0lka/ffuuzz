package anomaly

import (
	"context"
	"encoding/json"
	"math"
	"reflect"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

// Pin the quantile convention and population variance with known samples.
func TestBaselineMetricQuantilesAndStableMoments(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		values                      []float64
		p50, p90, p99, mean, stddev float64
	}{
		{"three", []float64{30, 10, 20}, 20, 30, 30, 20, math.Sqrt(200.0 / 3)},
		{"upper_median", []float64{40, 10, 30, 20}, 30, 40, 40, 25, math.Sqrt(125)},
		{"identical", []float64{7, 7, 7}, 7, 7, 7, 7, 0},
		{"empty_bodies", []float64{0, 0, 0}, 0, 0, 0, 0, 0},
		{"large_close_values", []float64{1e15, 1e15 + 1, 1e15 + 2}, 1e15 + 1, 1e15 + 2, 1e15 + 2, 1e15 + 1, math.Sqrt(2.0 / 3)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := append([]float64(nil), tc.values...)
			m := baselineMetric(tc.values)
			if m == nil || m.P50 != tc.p50 || *m.P90 != tc.p90 || *m.P99 != tc.p99 || m.Mean != tc.mean || math.Abs(m.StdDev-tc.stddev) > 1e-9 {
				t.Fatalf("wrong profile: %+v", m)
			}
			if !reflect.DeepEqual(tc.values, before) {
				t.Fatal("statistics sorted caller-owned measurements")
			}
		})
	}
	values := make([]float64, 100)
	for i := range values {
		values[i] = float64(i + 1)
	}
	m := baselineMetric(values)
	if m.P50 != 51 || *m.P90 != 90 || *m.P99 != 99 || m.Min != 1 || m.Max != 100 || m.Mean != 50.5 {
		t.Fatal("tail quantiles collapsed to maximum for a larger sample", m)
	}
	for _, values := range [][]float64{nil, {-1}, {math.NaN()}, {math.Inf(1)}, {0, math.MaxFloat64}, make([]float64, model.MaxBaselineSamples+1)} {
		if baselineMetric(values) != nil {
			t.Fatal("invalid or unbounded measurements accepted")
		}
	}
}

func statisticalControls() *BaselineEntry {
	controls := make([]replayer.ExchangeResult, 3)
	for i := range controls {
		controls[i] = replayer.ExchangeResult{RequestSent: true, StatusCode: 200, DurationMs: int64((i + 1) * 10), RespBody: make([]byte, (i+1)*10)}
	}
	controls[2].StatusCode = 201
	return LiveBaseline(controls, model.RequestData{Method: "GET", Path: "/target"}, "https://target.test")
}

// Scores keep their sign and status counts come only from healthy controls.
func TestFreshStatisticsSignedScoresAndStatusFrequency(t *testing.T) {
	baseline := statisticalControls()
	before, _ := json.Marshal(baseline)
	profile := freshStatistics(baseline)
	result := replayer.ExchangeResult{RequestSent: true, StatusCode: 200, DurationMs: 40}
	comparison := profile.compare(result)
	wantZ := 20 / math.Sqrt(200.0/3)
	if comparison.SampleCount != 3 || math.Abs(*comparison.LatencyMs.ZScore-wantZ) > 1e-9 || math.Abs(*comparison.ResponseSize.ZScore+wantZ) > 1e-9 || comparison.StatusCount != 2 || comparison.StatusFraction != 2.0/3 {
		t.Fatalf("wrong comparison: %+v", comparison)
	}
	if !reflect.DeepEqual(comparison.StatusDistribution, []model.BaselineStatusFrequency{{StatusCode: 200, Count: 2}, {StatusCode: 201, Count: 1}}) {
		t.Fatal("status distribution is not counted and sorted", comparison.StatusDistribution)
	}
	result.StatusCode = 503
	unseen := profile.compare(result)
	if unseen.ObservedStatus != 503 || unseen.StatusCount != 0 || unseen.StatusFraction != 0 {
		t.Fatal("unseen status received control support")
	}
	after, _ := json.Marshal(baseline)
	if string(before) != string(after) {
		t.Fatal("comparison changed fresh controls")
	}
}

func TestStatisticsZeroVarianceAndNumericRangeAreExplicit(t *testing.T) {
	for _, observed := range []float64{10, 20} {
		comparison := compareMetric(*baselineMetric([]float64{10, 10, 10}), observed)
		if comparison.ZScore != nil || comparison.ZScoreUnavailable != "zero_variance" {
			t.Fatal("zero variance fabricated a numeric score", comparison)
		}
		if _, err := json.Marshal(comparison); err != nil {
			t.Fatal(err)
		}
	}
	comparison := compareMetric(model.BaselineMetric{Mean: 1, StdDev: math.SmallestNonzeroFloat64}, 2)
	if comparison.ZScore != nil || comparison.ZScoreUnavailable != "numeric_range" {
		t.Fatal("infinite score escaped", comparison)
	}
	// Real replay durations remain finite even near the int64 representation limit.
	if m := baselineMetric([]float64{0, float64(math.MaxInt64), float64(math.MaxInt64)}); m == nil || math.IsInf(m.StdDev, 0) {
		t.Fatal(m)
	}
}

func TestFreshStatisticsRejectsUnhealthyPartialAndUnboundedControls(t *testing.T) {
	for _, change := range []func(*BaselineEntry){
		func(b *BaselineEntry) { b.Controls = b.Controls[:2] },
		func(b *BaselineEntry) { b.Controls = make([]replayer.ExchangeResult, model.MaxBaselineSamples+1) },
		func(b *BaselineEntry) { b.Controls[1].StatusCode = 500 },
		func(b *BaselineEntry) { b.Controls[1].StatusCode = 99 },
		func(b *BaselineEntry) { b.Controls[1].DurationMs = -1 },
		func(b *BaselineEntry) { b.Controls[1].RequestSent = false },
		func(b *BaselineEntry) { b.Controls[1].BodyTruncated = true },
		func(b *BaselineEntry) { b.Controls[1].Err = context.DeadlineExceeded },
		func(b *BaselineEntry) { b.Controls[1].ContextErr = context.Canceled },
	} {
		b := statisticalControls()
		change(b)
		if freshStatistics(b) != nil {
			t.Fatal("invalid controls supplied statistics")
		}
	}
	if freshStatistics(nil) != nil {
		t.Fatal("missing controls supplied statistics")
	}
}

// Attaching statistics must preserve detector decisions and isolate hit ownership.
func TestMultiDetectorStatisticsPreserveHitsAndOwnTheirData(t *testing.T) {
	cfg := model.AnomalyConfig{DetectStatusCodeChanges: true, DetectResponseSize: true, ResponseSizePercent: 1, ResponseSizeMinDelta: 1, LatencyMultiplier: 2}
	detector := NewMultiDetector(cfg, zerolog.Nop())
	baseline := statisticalControls()
	exchange := model.Exchange{Request: model.RequestData{Method: "GET", Path: "/target"}}
	result := replayer.ExchangeResult{RequestSent: true, StatusCode: 403, DurationMs: 1000, RespBody: make([]byte, 200)}
	var original []AnomalyHit
	for _, d := range detector.detectors {
		original = append(original, d.Detect(exchange, result, baseline, cfg)...)
	}
	hits := detector.Detect(exchange, result, baseline, cfg)
	if len(hits) != 3 || len(original) != len(hits) {
		t.Fatal("statistics changed hit count", len(hits), len(original))
	}
	for i := range hits {
		if hits[i].Details.Statistics == nil {
			t.Fatal("finding lost statistical evidence")
		}
		copy := hits[i]
		copy.Details.Statistics = nil
		if !reflect.DeepEqual(copy, original[i]) {
			t.Fatal("statistics changed formal rule or detector evidence")
		}
	}
	hits[0].Details.Statistics.StatusDistribution[0].Count = 999
	*hits[0].Details.Statistics.LatencyMs.Baseline.P90 = 999
	*hits[0].Details.Statistics.LatencyMs.ZScore = 999
	if hits[1].Details.Statistics.StatusDistribution[0].Count != 2 || *hits[1].Details.Statistics.LatencyMs.Baseline.P90 != 30 || *hits[1].Details.Statistics.LatencyMs.ZScore == 999 {
		t.Fatal("findings share mutable statistical evidence")
	}
	// Legacy P50, partial replies and failed requests cannot produce these scores.
	for _, baseline := range []*BaselineEntry{nil, {P50Ms: 20, StatusCode: 200}} {
		for _, hit := range detector.Detect(exchange, result, baseline, cfg) {
			if hit.Details.Statistics != nil {
				t.Fatal("recorded P50 substituted for live controls")
			}
		}
	}
	for _, change := range []func(*replayer.ExchangeResult){
		func(r *replayer.ExchangeResult) { r.BodyTruncated = true },
		func(r *replayer.ExchangeResult) { r.ContextErr = context.Canceled },
		func(r *replayer.ExchangeResult) { r.Err = context.DeadlineExceeded },
		func(r *replayer.ExchangeResult) { r.DurationMs = -1 },
	} {
		candidate := result
		change(&candidate)
		for _, hit := range detector.Detect(exchange, candidate, baseline, cfg) {
			if hit.Details.Statistics != nil {
				t.Fatal("incomplete observation supplied a score")
			}
		}
	}
	cleanCfg := model.AnomalyConfig{DetectResponseSize: true, ResponseSizePercent: 1e9, ResponseSizeMinDelta: 1}
	if hits := NewMultiDetector(cleanCfg, zerolog.Nop()).Detect(exchange, result, baseline, cleanCfg); len(hits) != 0 {
		t.Fatal("descriptive scores invented a finding")
	}
}
