package model

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
	"time"
)

func statisticsSnapshot() BaselineSnapshot {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	p90, p99 := 30.0, 30.0
	return BaselineSnapshot{SchemaVersion: 1, Source: "live_control", CampaignID: "campaign", RequestKey: strings.Repeat("a", 64), TargetHash: strings.Repeat("b", 64), ContextHash: strings.Repeat("c", 64), PrefixLength: 1, MeasuredAt: now, ExpiresAt: now.Add(time.Minute), Quality: "ready", SampleCount: 3, StatusCodes: []int{200, 201}, StatisticsVersion: 1, StatusDistribution: []BaselineStatusFrequency{{StatusCode: 200, Count: 2}, {StatusCode: 201, Count: 1}}, LatencyMs: &BaselineMetric{Min: 10, Max: 30, P50: 20, P90: &p90, P99: &p99, Mean: 20, StdDev: 8}, ResponseSize: &BaselineMetric{Min: 10, Max: 30, P50: 20, P90: &p90, P99: &p99, Mean: 20, StdDev: 8}}
}

// Old JSON stays readable without presenting unmeasured quantiles as zero.
func TestBaselineStatisticsLegacyRoundTrip(t *testing.T) {
	snapshot := statisticsSnapshot()
	snapshot.StatisticsVersion, snapshot.StatusDistribution = 0, nil
	snapshot.LatencyMs.P90, snapshot.LatencyMs.P99 = nil, nil
	snapshot.ResponseSize.P90, snapshot.ResponseSize.P99 = nil, nil
	data, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"p90", "p99", "statistics_version", "status_distribution"} {
		if strings.Contains(string(data), field) {
			t.Fatal("legacy history invented statistics", field)
		}
	}
	var decoded BaselineSnapshot
	if err := json.Unmarshal(data, &decoded); err != nil || decoded.Validate() != nil || !decoded.Current(snapshot.MeasuredAt) || decoded.LatencyMs.P90 != nil {
		t.Fatal(decoded, err)
	}
	if decoded.RequestKey != snapshot.RequestKey || decoded.SchemaVersion != 1 {
		t.Fatal("additive profile changed baseline identity")
	}
	// Zero is a measured tail value and must survive JSON's omitempty behavior.
	snapshot = statisticsSnapshot()
	zero := 0.0
	snapshot.LatencyMs = &BaselineMetric{P90: &zero, P99: &zero}
	data, err = json.Marshal(snapshot)
	if err != nil || snapshot.Validate() != nil || !strings.Contains(string(data), `"p90":0`) || !strings.Contains(string(data), `"p99":0`) {
		t.Fatal(string(data), err)
	}
}

func TestBaselineStatisticsValidation(t *testing.T) {
	if err := statisticsSnapshot().Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*BaselineSnapshot){
		"unknown_version":      func(s *BaselineSnapshot) { s.StatisticsVersion = 2 },
		"missing_version":      func(s *BaselineSnapshot) { s.StatisticsVersion = 0 },
		"missing_p90":          func(s *BaselineSnapshot) { s.LatencyMs.P90 = nil },
		"missing_p99":          func(s *BaselineSnapshot) { s.ResponseSize.P99 = nil },
		"missing_tails":        func(s *BaselineSnapshot) { s.ResponseSize.P90, s.ResponseSize.P99 = nil, nil },
		"nan_tail":             func(s *BaselineSnapshot) { *s.LatencyMs.P90 = math.NaN() },
		"infinite_tail":        func(s *BaselineSnapshot) { *s.LatencyMs.P99 = math.Inf(1) },
		"tail_below_median":    func(s *BaselineSnapshot) { *s.LatencyMs.P90 = 19 },
		"tails_unordered":      func(s *BaselineSnapshot) { *s.LatencyMs.P99 = 29 },
		"tail_above_max":       func(s *BaselineSnapshot) { *s.LatencyMs.P99 = 31 },
		"negative_tail":        func(s *BaselineSnapshot) { *s.LatencyMs.P90 = -1 },
		"unbounded_sample":     func(s *BaselineSnapshot) { s.SampleCount = MaxBaselineSamples + 1 },
		"missing_distribution": func(s *BaselineSnapshot) { s.StatusDistribution = nil },
		"missing_count":        func(s *BaselineSnapshot) { s.StatusDistribution[0].Count = 0 },
		"negative_count":       func(s *BaselineSnapshot) { s.StatusDistribution[0].Count = -1 },
		"wrong_total":          func(s *BaselineSnapshot) { s.StatusDistribution[0].Count = 1 },
		"count_overflow":       func(s *BaselineSnapshot) { s.StatusDistribution[0].Count = math.MaxInt },
		"duplicate_status":     func(s *BaselineSnapshot) { s.StatusDistribution[1].StatusCode = 200 },
		"wrong_status":         func(s *BaselineSnapshot) { s.StatusDistribution[0].StatusCode = 202 },
		"server_error":         func(s *BaselineSnapshot) { s.StatusCodes[1], s.StatusDistribution[1].StatusCode = 500, 500 },
	} {
		t.Run(name, func(t *testing.T) {
			snapshot := statisticsSnapshot()
			change(&snapshot)
			if snapshot.Validate() == nil {
				t.Fatal("malformed statistics accepted")
			}
		})
	}
}
