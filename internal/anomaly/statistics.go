package anomaly

import (
	"math"
	"sort"

	"ffuuzz/internal/model"
)

// liveStatistics only summarizes this replay context's completed controls.
type liveStatistics struct {
	samples  int
	latency  *model.BaselineMetric
	size     *model.BaselineMetric
	statuses []model.BaselineStatusFrequency
}

func freshStatistics(baseline *BaselineEntry) *liveStatistics {
	if baseline == nil || len(baseline.Controls) < 3 || len(baseline.Controls) > model.MaxBaselineSamples {
		return nil
	}
	// Reject the entire sample if one control is unhealthy or incomplete.
	durations := make([]float64, 0, len(baseline.Controls))
	sizes := make([]float64, 0, len(baseline.Controls))
	counts := make(map[int]int)
	for _, control := range baseline.Controls {
		if !CompleteResponse(control) || control.StatusCode >= 500 || control.DurationMs < 0 {
			return nil
		}
		durations = append(durations, float64(control.DurationMs))
		sizes = append(sizes, float64(len(control.RespBody)))
		counts[control.StatusCode]++
	}

	// Stable ordering makes serialized profiles reproducible without raw bodies.
	profile := &liveStatistics{samples: len(durations), latency: baselineMetric(durations), size: baselineMetric(sizes)}
	if profile.latency == nil || profile.size == nil {
		return nil
	}
	for status, count := range counts {
		profile.statuses = append(profile.statuses, model.BaselineStatusFrequency{StatusCode: status, Count: count})
	}
	sort.Slice(profile.statuses, func(i, j int) bool { return profile.statuses[i].StatusCode < profile.statuses[j].StatusCode })
	return profile
}

// baselineMetric preserves the upper P50 used by existing latency rules.
// P90/P99 use nearest rank; three samples therefore have P90 = P99 = max.
func baselineMetric(values []float64) *model.BaselineMetric {
	if len(values) == 0 || len(values) > model.MaxBaselineSamples {
		return nil
	}
	values = append([]float64(nil), values...)
	for _, value := range values {
		if value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
			return nil
		}
	}
	sort.Float64s(values)
	p90 := values[(90*len(values)+99)/100-1]
	p99 := values[(99*len(values)+99)/100-1]
	metric := &model.BaselineMetric{Min: values[0], Max: values[len(values)-1], P50: values[len(values)/2], P90: &p90, P99: &p99}

	// Welford's recurrence avoids subtracting two large, nearly equal moments.
	var m2 float64
	for i, value := range values {
		delta := value - metric.Mean
		metric.Mean += delta / float64(i+1)
		m2 += delta * (value - metric.Mean)
	}
	metric.StdDev = math.Sqrt(math.Max(0, m2/float64(len(values))))
	if math.IsNaN(metric.StdDev) || math.IsInf(metric.StdDev, 0) || math.IsNaN(metric.Mean) || math.IsInf(metric.Mean, 0) {
		return nil
	}
	return metric
}

func compareMetric(baseline model.BaselineMetric, observed float64) model.BaselineMetricComparison {
	// Each finding owns its optional quantile pointers as well as its score.
	if baseline.P90 != nil {
		p90, p99 := *baseline.P90, *baseline.P99
		baseline.P90, baseline.P99 = &p90, &p99
	}
	comparison := model.BaselineMetricComparison{Baseline: baseline, Observed: observed}
	if baseline.StdDev == 0 {
		comparison.ZScoreUnavailable = "zero_variance"
		return comparison
	}
	z := (observed - baseline.Mean) / baseline.StdDev
	if math.IsNaN(z) || math.IsInf(z, 0) {
		comparison.ZScoreUnavailable = "numeric_range"
		return comparison
	}
	comparison.ZScore = &z
	return comparison
}

func (profile *liveStatistics) compare(result model.ExchangeResult) *model.BaselineComparison {
	comparison := &model.BaselineComparison{
		StatisticsVersion:  model.BaselineStatisticsVersion,
		SampleCount:        profile.samples,
		LatencyMs:          compareMetric(*profile.latency, float64(result.DurationMs)),
		ResponseSize:       compareMetric(*profile.size, float64(len(result.RespBody))),
		StatusDistribution: append([]model.BaselineStatusFrequency(nil), profile.statuses...),
		ObservedStatus:     result.StatusCode,
	}
	// This empirical fraction is not a probability that the finding is valid.
	for _, status := range profile.statuses {
		if status.StatusCode == result.StatusCode {
			comparison.StatusCount = status.Count
			comparison.StatusFraction = float64(status.Count) / float64(profile.samples)
			break
		}
	}
	return comparison
}
