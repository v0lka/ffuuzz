package triage

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"

	"ffuuzz/internal/model"
)

// ExtractFeatures is versioned, deterministic and performs no training/inference.
// Missing measurements stay absent; a captured prefix is never a body length.
func ExtractFeatures(e *model.FindingEvidence) *model.FindingFeatures {
	f := &model.FindingFeatures{SchemaVersion: 1, Values: map[string]any{}, Missing: []string{}}
	input, _ := json.Marshal(e)
	h := sha256.Sum256(input)
	f.InputSHA256 = hex.EncodeToString(h[:])
	if e == nil || e.State != "ready" {
		f.Missing = append(f.Missing, "candidate_observation")
		return f
	}
	v := f.Values
	v["finding_type"] = string(e.FindingType)
	if r := e.CandidateRequest; r != nil {
		v["method"], v["path_segments"], v["query_parameters"] = r.Method, r.PathSegments, r.QueryParameters
		if r.Body.State != "missing" && r.Body.State != "not_captured" && r.Body.State != "invalid_base64" && r.Body.State != "size_limit" {
			v["request_captured_bytes"] = r.Body.CapturedBytes
		} else {
			f.Missing = append(f.Missing, "request_captured_bytes")
		}
	}
	var candidateMs, controlMs, candidateBytes, controlBytes []float64
	var candidateStatuses, controlStatuses []float64
	var candidateHeaders, controlHeaders []float64
	candidateCount, controlCount, timeouts, transportErrors, partial := 0, 0, 0, 0, 0
	for _, s := range e.Samples {
		if s.Role != "candidate" && s.Role != "control_before" && s.Role != "control_after" {
			continue
		}
		if s.Outcome == "cancelled" || s.Outcome == "unreached" || s.Outcome == "unknown" {
			continue
		}
		isCandidate := s.Role == "candidate"
		if isCandidate {
			candidateCount++
		} else {
			controlCount++
		}
		if s.Outcome == "timeout" {
			timeouts++
		}
		if s.Outcome == "transport_error" {
			transportErrors++
		}
		if s.Body.Truncated {
			partial++
		}
		// A timeout duration is censored, not successful response latency.
		if s.Outcome != "response" && s.Outcome != "server_error" {
			continue
		}
		if isCandidate {
			if s.DurationMs >= 0 {
				candidateMs = append(candidateMs, float64(s.DurationMs))
			}
			candidateStatuses = append(candidateStatuses, float64(s.Status))
		} else {
			if s.DurationMs >= 0 {
				controlMs = append(controlMs, float64(s.DurationMs))
			}
			controlStatuses = append(controlStatuses, float64(s.Status))
		}
		if s.ResponseComplete == nil || !*s.ResponseComplete {
			continue
		}
		if s.ObservedBytes != nil && *s.ObservedBytes >= 0 {
			if isCandidate {
				candidateBytes = append(candidateBytes, float64(*s.ObservedBytes))
			} else {
				controlBytes = append(controlBytes, float64(*s.ObservedBytes))
			}
		}
		if s.HeaderCount != nil && *s.HeaderCount >= 0 {
			if isCandidate {
				candidateHeaders = append(candidateHeaders, float64(*s.HeaderCount))
			} else {
				controlHeaders = append(controlHeaders, float64(*s.HeaderCount))
			}
		}
	}
	// Recorded initial response is a fallback only; it never supplies controls
	// and cannot replace a reduced candidate's own proof.
	if len(candidateMs) == 0 && candidateCount == 0 && e.CandidateResponse != nil {
		r := e.CandidateResponse
		// Legacy recorded responses do not prove successful HTTP completion.
		// Retain their observed duration separately from complete replay latency.
		if r.DurationMs >= 0 {
			v["initial_response_observed_ms"] = r.DurationMs
		}
		candidateStatuses = append(candidateStatuses, float64(r.Status))
		if r.HeaderCount != nil {
			candidateHeaders = append(candidateHeaders, float64(*r.HeaderCount))
		}
	}
	v["candidate_samples"], v["control_samples"] = candidateCount, controlCount
	v["timeout_samples"], v["transport_error_samples"], v["partial_body_samples"] = timeouts, transportErrors, partial
	for _, metric := range []struct {
		name   string
		values []float64
	}{
		{"candidate_latency_ms", candidateMs}, {"control_latency_ms", controlMs},
		{"candidate_body_bytes", candidateBytes}, {"control_body_bytes", controlBytes},
		{"candidate_header_count", candidateHeaders}, {"control_header_count", controlHeaders},
	} {
		if len(metric.values) == 0 {
			f.Missing = append(f.Missing, metric.name)
			continue
		}
		v[metric.name] = median(metric.values)
	}
	for _, status := range []struct {
		name   string
		values []float64
	}{{"candidate_status", candidateStatuses}, {"control_status", controlStatuses}} {
		if len(status.values) == 0 {
			f.Missing = append(f.Missing, status.name)
			continue
		}
		counts := map[int]int{}
		best, count := 0, 0
		for _, s := range status.values {
			n := int(s)
			if n < 100 || n > 599 {
				continue
			}
			counts[n]++
			if counts[n] > count || counts[n] == count && n < best {
				best, count = n, counts[n]
			}
		}
		if count > 0 {
			v[status.name] = best
			v[status.name+"_variants"] = len(counts)
		} else {
			f.Missing = append(f.Missing, status.name)
		}
	}
	for _, name := range []string{"latency_ms", "body_bytes", "header_count"} {
		c, cok := v["candidate_"+name].(float64)
		b, bok := v["control_"+name].(float64)
		if cok && bok {
			v[name+"_delta"] = c - b
			if b > 0 {
				v[name+"_ratio"] = c / b
			}
		}
	}
	return f
}

func median(v []float64) float64 {
	sort.Float64s(v)
	n := len(v)
	if n%2 == 1 {
		return v[n/2]
	}
	return (v[n/2-1] + v[n/2]) / 2
}
