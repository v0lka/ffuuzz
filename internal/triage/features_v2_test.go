package triage

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

// Complete wire measurements can coexist with a bounded, truncated saved prefix.
func featureV2Fixture() (*model.Finding, *model.ArtifactPayload) {
	proof := &model.ServerErrorEvidence{Verdict: "confirmed", HTTPStatus: 500, Runs: 3, CompletedRuns: 3, MatchedRuns: 2, HealthyControlPairs: 3}
	for run := 1; run <= 3; run++ {
		for role, name := range []string{"control_before", "candidate", "control_after"} {
			status, outcome := 200, "response"
			duration, body := run*3+role*2, run*20+role*10
			if role == 1 {
				duration, body = run*10+5, run*100+40
				if run < 3 {
					status, outcome = 500, "server_error"
				}
			}
			proof.Samples = append(proof.Samples, model.ServerErrorSample{Run: run, Role: name, Outcome: outcome, HTTPStatus: status, ObservedMs: int64(duration), Response: &model.ResponseCapture{ObservedBytes: body, CapturedBytes: 5, Truncated: true, Complete: true}})
		}
	}
	f := &model.Finding{Endpoint: "/PRIVATE_ROUTE/123?token=PRIVATE_QUERY", Type: model.FindingServerError, MutationType: "xml:PRIVATE_OPERATOR", Details: model.FindingDetails{ServerErrorEvidence: proof}}
	p := &model.ArtifactPayload{Session: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "POST"}, Response: model.ResponseData{Status: 500}}}}}
	return f, p
}

func TestFeatureV2MeasuredContextAndPrivateBoundary(t *testing.T) {
	f, p := featureV2Fixture()
	e := BuildFindingEvidence(f, p)
	features := ExtractFeaturesV2(e)
	if features.SchemaVersion != 2 || features.Values["endpoint_pattern"] != "parameterized" || features.Values["mutation_type"] != "xml" || features.Values["reproduction_completed_runs"] != 3 || features.Values["reproduction_matched_runs"] != 2 || features.Values["reproducibility_rate"] != float64(2)/3 {
		t.Fatal(features)
	}
	for _, metric := range []string{"latency", "body"} {
		if features.Values["baseline_"+metric+"_pairs"] != 3 || math.Abs(features.Values["baseline_"+metric+"_correlation"].(float64)-1) > 1e-12 {
			t.Fatal("measured correlation missing", features)
		}
	}
	public, _ := json.Marshal(e)
	featureJSON, _ := json.Marshal(features)
	for _, data := range [][]byte{public, featureJSON} {
		if strings.Contains(string(data), "PRIVATE_") || strings.Contains(string(data), "feature_context") {
			t.Fatal("private feature context escaped", string(data))
		}
	}
	if strings.Contains(string(public), "endpoint_pattern") || strings.Contains(string(public), "reproducibility_rate") {
		t.Fatal("existing evidence/LLM wire contract changed")
	}
	if !reflect.DeepEqual(features, ExtractFeaturesV2(e)) {
		t.Fatal("non-deterministic projection")
	}
}

func TestFeatureV2LegacyIdentityAndNoModelFeedback(t *testing.T) {
	f, p := featureV2Fixture()
	e := BuildFindingEvidence(f, p)
	legacy := ExtractFeatures(e)
	v2 := ExtractFeaturesV2(e)
	e.FeatureContext.MutationType = "json"
	if !reflect.DeepEqual(legacy, ExtractFeatures(e)) || v2.InputSHA256 == ExtractFeaturesV2(e).InputSHA256 {
		t.Fatal("legacy hash changed or V2 context was not bound")
	}
	v2 = ExtractFeaturesV2(e)
	score := .99
	e.MLScore = &model.MLScore{Score: &score, Detector: "PRIVATE_MODEL"}
	if !reflect.DeepEqual(v2, ExtractFeaturesV2(e)) {
		t.Fatal("previous model output entered feature identity")
	}
}

func TestFeatureV2RouteAndMutationVocabulary(t *testing.T) {
	for _, tc := range []struct{ path, want string }{
		{"/", "root"}, {"/PRIVATE_ROUTE/name", "literal"}, {"/items/42", "parameterized"}, {"/items/%34%32", "parameterized"}, {"/items/{id}", "parameterized"}, {"/items/:id", "parameterized"},
		{"/items/3b21877c-636f-4733-b3d9-b1bc00e5f2c2", "parameterized"}, {"/assets/application.js", "static"}, {"https://PRIVATE_HOST/login?token=PRIVATE_QUERY", "auth"},
		{"", ""}, {"bad%xx", ""}, {"relative/path", ""}, {"/line%0abreak", ""}, {strings.Repeat("x", 4097), ""},
	} {
		if got := featureEndpointPattern(tc.path); got != tc.want {
			t.Fatalf("route projection = %q; want %q", got, tc.want)
		}
	}
	f, p := featureV2Fixture()
	for _, tc := range []struct {
		ops  []string
		want string
	}{
		{[]string{"json:PRIVATE_A", "json:PRIVATE_B"}, "json"}, {[]string{"xml:PRIVATE", "auth:PRIVATE"}, "combined"}, {[]string{"seq:PRIVATE"}, "sequence"}, {[]string{"PRIVATE_UNKNOWN"}, "other"}, {make([]string, 65), ""},
	} {
		p.MutationOps = tc.ops
		if got := featureMutationType(f, p); got != tc.want {
			t.Fatal(got, tc.want)
		}
	}
}

// Incomplete, duplicate or censored observations cannot supply a full trial pair.
func TestFeatureV2CorrelationMissingAndZeroAreDistinct(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func(*model.FindingEvidence)
		pairs int
	}{
		{"too_few", func(e *model.FindingEvidence) { e.Samples = e.Samples[:6] }, 2},
		{"duplicate", func(e *model.FindingEvidence) { e.Samples = append(e.Samples, e.Samples[1]) }, 2},
		{"timeout", func(e *model.FindingEvidence) { e.Samples[1].Outcome = "timeout" }, 2},
		{"incomplete", func(e *model.FindingEvidence) { no := false; e.Samples[1].ResponseComplete = &no }, 2},
		{"unknown_completeness", func(e *model.FindingEvidence) { e.Samples[1].ResponseComplete = nil }, 2},
		{"bad_run", func(e *model.FindingEvidence) { e.Samples[1].Run = 0 }, 2},
		{"constant", func(e *model.FindingEvidence) {
			for i := range e.Samples {
				e.Samples[i].DurationMs = 10
				n := 40
				e.Samples[i].ObservedBytes = &n
			}
		}, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, p := featureV2Fixture()
			e := BuildFindingEvidence(f, p)
			tc.edit(e)
			x := ExtractFeaturesV2(e)
			if x.Values["baseline_latency_pairs"] != tc.pairs || x.Values["baseline_body_pairs"] != tc.pairs || x.Values["baseline_latency_correlation"] != nil || x.Values["baseline_body_correlation"] != nil || !slices.Contains(x.Missing, "baseline_body_correlation") {
				t.Fatal(x)
			}
		})
	}
	for _, tc := range []struct {
		pairs [][2]float64
		want  float64
	}{
		{[][2]float64{{10, 20}, {20, 10}, {30, 20}}, 0}, {[][2]float64{{10, 30}, {20, 20}, {30, 10}}, -1},
	} {
		coefficient, ok := featureCorrelation(tc.pairs)
		if !ok || math.Abs(coefficient-tc.want) > 1e-12 {
			t.Fatal("zero or signed coefficient lost", coefficient, ok)
		}
	}
}

func TestFeatureV2ReproductionRequiresCompletedSelectedProof(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*model.ServerErrorEvidence)
	}{
		{"no_count", func(e *model.ServerErrorEvidence) { e.CompletedRuns = 0 }}, {"incomplete", func(e *model.ServerErrorEvidence) { e.Verdict = "incomplete" }},
		{"unstable", func(e *model.ServerErrorEvidence) { e.HealthyControlPairs = 2 }}, {"invalid_ratio", func(e *model.ServerErrorEvidence) { e.MatchedRuns = 4 }},
		{"false_verdict", func(e *model.ServerErrorEvidence) { e.MatchedRuns = 0 }}, {"wrong_trials", func(e *model.ServerErrorEvidence) { e.Samples[1].Run = 0 }},
		{"unreached", func(e *model.ServerErrorEvidence) { e.Samples[1].Outcome = "unreached" }},
		{"contradictory_matches", func(e *model.ServerErrorEvidence) { e.Samples[1].Outcome, e.Samples[1].HTTPStatus = "response", 200 }},
		{"unhealthy_control", func(e *model.ServerErrorEvidence) {
			e.Samples[0].Outcome, e.Samples[0].HTTPStatus = "server_error", 500
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, p := featureV2Fixture()
			tc.edit(f.Details.ServerErrorEvidence)
			f.Reproducibility = 1
			x := ExtractFeaturesV2(BuildFindingEvidence(f, p))
			if x.Values["reproducibility_rate"] != nil || !slices.Contains(x.Missing, "reproducibility_rate") {
				t.Fatal("unmeasured persisted ratio used", x)
			}
		})
	}
	// The minimized candidate's own proof replaces the historical original proof.
	f, p := featureV2Fixture()
	copyProof := *f.Details.ServerErrorEvidence
	copyProof.Samples = slices.Clone(copyProof.Samples)
	copyProof.Verdict, copyProof.MatchedRuns = "not_reproduced", 0
	for i := range copyProof.Samples {
		if copyProof.Samples[i].Role == "candidate" {
			copyProof.Samples[i].HTTPStatus, copyProof.Samples[i].Outcome = 200, "response"
		}
	}
	p.Minimization = &model.MinimizationRecord{Info: &model.MinimizationInfo{Changed: true, ServerErrorEvidence: &copyProof}}
	x := ExtractFeaturesV2(BuildFindingEvidence(f, p))
	if x.Values["reproducibility_rate"] != float64(0) {
		t.Fatal("minimized proof replaced by old proof", x)
	}
}

// A limited prefix must not be represented as the complete paired population.
func TestFeatureV2SampleLimitAndHistoricalControlAreMissing(t *testing.T) {
	f, p := featureV2Fixture()
	e := BuildFindingEvidence(f, p)
	e.Limitations = append(e.Limitations, "sample_limit")
	x := ExtractFeaturesV2(e)
	for _, name := range []string{"baseline_latency_pairs", "baseline_body_pairs", "baseline_latency_correlation", "baseline_body_correlation"} {
		if _, present := x.Values[name]; present || !slices.Contains(x.Missing, name) {
			t.Fatal("limited samples supplied an apparent complete measurement", x)
		}
	}
	// The captured original response cannot substitute for live controls.
	f.Details.ServerErrorEvidence = nil
	f.Reproducibility = 1
	p.ServerErrorControlSession = &model.RecordingSession{Entries: slices.Clone(p.Session.Entries)}
	x = ExtractFeaturesV2(BuildFindingEvidence(f, p))
	if x.Values["baseline_body_pairs"] != 0 || x.Values["baseline_latency_pairs"] != 0 || x.Values["reproducibility_rate"] != nil {
		t.Fatal("historical response or default finding field used as a measurement", x)
	}
}

// Formal and timeout proofs retain their distinct match and censoring semantics.
func TestFeatureV2FormalAndTimeoutProofCounters(t *testing.T) {
	f, p := featureV2Fixture()
	server := f.Details.ServerErrorEvidence
	formal := &model.FormalEvidence{Verdict: "confirmed", Runs: 3, CompletedRuns: 3, MatchedRuns: 2, ControlSamples: 6}
	timeouts := &model.TimeoutEvidence{Verdict: "confirmed", Runs: 3, CompletedRuns: 3, MatchedRuns: 2, HealthyControlPairs: 3}
	for _, s := range server.Samples {
		matched := s.Role == "candidate" && s.Run < 3
		formal.Samples = append(formal.Samples, model.FormalSample{Run: s.Run, Role: s.Role, Outcome: "response", HTTPStatus: s.HTTPStatus, ObservedMs: s.ObservedMs, Matched: matched, Response: s.Response})
		timeout := model.TimeoutSample{Run: s.Run, Role: s.Role, Outcome: "response", HTTPStatus: 200, ObservedMs: s.ObservedMs, Response: s.Response}
		if matched {
			timeout.Outcome, timeout.HTTPStatus, timeout.Response = "timeout", 0, nil
		}
		timeouts.Samples = append(timeouts.Samples, timeout)
	}
	f.Type, f.Details.ServerErrorEvidence, f.Details.FormalEvidence = model.FindingRegexMatch, nil, formal
	x := ExtractFeaturesV2(BuildFindingEvidence(f, p))
	if x.Values["reproducibility_rate"] != float64(2)/3 || x.Values["baseline_body_pairs"] != 3 {
		t.Fatal(x)
	}
	formal.Samples[1].Matched = false
	if x = ExtractFeaturesV2(BuildFindingEvidence(f, p)); x.Values["reproducibility_rate"] != nil {
		t.Fatal("contradictory formal counters accepted", x)
	}
	f.Type, f.Details.FormalEvidence, f.Details.TimeoutEvidence = model.FindingTimeout, nil, timeouts
	x = ExtractFeaturesV2(BuildFindingEvidence(f, p))
	if x.Values["reproducibility_rate"] != float64(2)/3 || x.Values["baseline_body_pairs"] != 1 || x.Values["baseline_latency_correlation"] != nil {
		t.Fatal("timeout counted as complete latency/body", x)
	}
	timeouts.Samples[0].Outcome = "transport_error"
	if x = ExtractFeaturesV2(BuildFindingEvidence(f, p)); x.Values["reproducibility_rate"] != nil {
		t.Fatal("unhealthy timeout controls accepted", x)
	}
}
