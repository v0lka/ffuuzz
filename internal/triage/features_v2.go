package triage

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"slices"

	"ffuuzz/internal/model"
)

var addedFeatureNames = []string{
	"endpoint_pattern", "mutation_type", "baseline_latency_correlation", "baseline_body_correlation",
	"baseline_latency_pairs", "baseline_body_pairs", "reproducibility_rate",
	"reproduction_completed_runs", "reproduction_matched_runs",
}

// V1 remains unchanged for old models; V2 binds additional observations explicitly.
func ExtractFeaturesV2(e *model.FindingEvidence) *model.FindingFeatures {
	f := ExtractFeatures(e)
	f.SchemaVersion = 2
	var context *model.FindingFeatureContext
	input := e
	if e != nil {
		context = e.FeatureContext
		// Prior model advice never participates in a V2 observation's identity.
		copyEvidence := *e
		copyEvidence.MLScore = nil
		input = &copyEvidence
	}
	data, _ := json.Marshal(struct {
		Version  int                          `json:"feature_schema_version"`
		Evidence *model.FindingEvidence       `json:"evidence"`
		Context  *model.FindingFeatureContext `json:"context"`
	}{2, input, context})
	h := sha256.Sum256(data)
	f.InputSHA256 = hex.EncodeToString(h[:])
	if e == nil || e.State != "ready" {
		return f
	}
	// Missing context never becomes an invented category or reproduction rate.
	if context != nil {
		if context.EndpointPattern != "" {
			f.Values["endpoint_pattern"] = context.EndpointPattern
		}
		if context.MutationType != "" {
			f.Values["mutation_type"] = context.MutationType
		}
		if r := context.Reproduction; r != nil && r.CompletedRuns >= 3 && r.CompletedRuns <= 20 && r.MatchedRuns >= 0 && r.MatchedRuns <= r.CompletedRuns {
			f.Values["reproduction_completed_runs"] = r.CompletedRuns
			f.Values["reproduction_matched_runs"] = r.MatchedRuns
			f.Values["reproducibility_rate"] = float64(r.MatchedRuns) / float64(r.CompletedRuns)
		}
	}
	// Correlation uses complete paired trials; captured prefixes do not set body size.
	if len(e.Samples) <= 60 && !slices.Contains(e.Limitations, "sample_limit") {
		latency, body := pairedFeatureValues(e.Samples)
		for _, metric := range []struct {
			name  string
			pairs [][2]float64
		}{{"latency", latency}, {"body", body}} {
			f.Values["baseline_"+metric.name+"_pairs"] = len(metric.pairs)
			if coefficient, ok := featureCorrelation(metric.pairs); ok {
				f.Values["baseline_"+metric.name+"_correlation"] = coefficient
			}
		}
	}
	for _, name := range addedFeatureNames {
		if _, exists := f.Values[name]; !exists {
			f.Missing = append(f.Missing, name)
		}
	}
	return f
}

// One run must contain exactly one before/candidate/after observation.
func pairedFeatureValues(samples []model.EvidenceSample) (latency, body [][2]float64) {
	type trial struct {
		roles [3]*model.EvidenceSample
		bad   bool
	}
	var runs [21]trial
	for i := range samples {
		s := &samples[i]
		if s.Run < 1 || s.Run > 20 {
			continue
		}
		role := -1
		switch s.Role {
		case "control_before":
			role = 0
		case "candidate":
			role = 1
		case "control_after":
			role = 2
		}
		if role < 0 || runs[s.Run].roles[role] != nil {
			runs[s.Run].bad = true
		} else {
			runs[s.Run].roles[role] = s
		}
	}
	for _, run := range runs[1:] {
		if run.bad {
			continue
		}
		for _, bodyMetric := range []bool{false, true} {
			var values [3]float64
			complete := true
			for role, sample := range run.roles {
				value, ok := pairedFeatureValue(sample, bodyMetric)
				complete = complete && ok
				values[role] = value
			}
			if complete {
				pair := [2]float64{values[1], (values[0] + values[2]) / 2}
				if bodyMetric {
					body = append(body, pair)
				} else {
					latency = append(latency, pair)
				}
			}
		}
	}
	return latency, body
}

func pairedFeatureValue(s *model.EvidenceSample, body bool) (float64, bool) {
	if s == nil || s.ResponseComplete == nil || !*s.ResponseComplete || s.Status < 100 || s.Status > 599 || s.Outcome != "response" && s.Outcome != "server_error" {
		return 0, false
	}
	value := float64(s.DurationMs)
	if body {
		if s.ObservedBytes == nil {
			return 0, false
		}
		value = float64(*s.ObservedBytes)
	}
	return value, value >= 0 && value <= 1e12
}

// Centered accumulation avoids cancellation from large offsets in small trials.
func featureCorrelation(pairs [][2]float64) (float64, bool) {
	if len(pairs) < 3 {
		return 0, false
	}
	mx, my, vx, vy, covariance := 0.0, 0.0, 0.0, 0.0, 0.0
	for i, pair := range pairs {
		dx, dy := pair[0]-mx, pair[1]-my
		mx += dx / float64(i+1)
		my += dy / float64(i+1)
		vx += dx * (pair[0] - mx)
		vy += dy * (pair[1] - my)
		covariance += dx * (pair[1] - my)
	}
	if vx <= 0 || vy <= 0 {
		return 0, false
	}
	coefficient := covariance / math.Sqrt(vx*vy)
	if math.IsNaN(coefficient) || math.IsInf(coefficient, 0) {
		return 0, false
	}
	return max(-1, min(1, coefficient)), true
}
