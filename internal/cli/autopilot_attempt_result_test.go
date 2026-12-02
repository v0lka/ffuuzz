package cli

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
)

func TestProjectAttemptResultMapsEvaluatorFactsWithoutRejudgingDetector(t *testing.T) {
	for _, test := range []struct {
		verdict string
		want    string
	}{
		{"confirmed", "reproduced"},
		{"not_reproduced", "not_reproduced"},
		{"unstable_control", "inconclusive"},
		{"baseline_server_error", "inconclusive"},
		{"comparison_limit", "inconclusive"},
	} {
		t.Run(test.verdict, func(t *testing.T) {
			result := model.ReproductionResult{Verdict: test.verdict, Runs: 3, CompletedRuns: 3, MatchedRuns: 1}
			if test.verdict == "confirmed" {
				result.MatchedRuns = 2
			}
			if test.verdict == "comparison_limit" {
				result.CompletedRuns, result.MatchedRuns = 1, 0
			}
			projected, err := projectAttemptResult(result, 3)
			if err != nil || projected.Verdict != test.want || projected.CompletionReason != "completed" || projected.Runs != result.Runs || projected.CompletedRuns != result.CompletedRuns || projected.MatchedRuns != result.MatchedRuns || projected.ErrorCode != "" {
				t.Fatal("projection changed evaluator facts", projected, err)
			}
			wantReason := ""
			if test.want == "inconclusive" {
				wantReason = result.Verdict
			}
			if projected.DetectorReason != wantReason {
				t.Fatal("projection lost the detector reason", projected)
			}
			// ML results have no public sample/control measurements. Their
			// absence must not substitute a new detector criterion.
			if projected.Samples != nil || projected.HealthyControls != 0 {
				t.Fatal("projection invented ML measurements", projected)
			}
		})
	}
}

func TestProjectAttemptResultOwnsSamplesAndMatchedPointers(t *testing.T) {
	matched := true
	result := model.ReproductionResult{Verdict: "confirmed", Runs: 3, CompletedRuns: 3, MatchedRuns: 2, HealthyControls: 6,
		Samples: []model.ReproductionSample{{Run: 1, Role: "candidate", Outcome: "server_error", HTTPStatus: 500, ObservedMs: 42, BodySHA256: strings.Repeat("a", 64), Matched: &matched}}}
	before, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}
	projected, err := projectAttemptResult(result, 3)
	if err != nil {
		t.Fatal(err)
	}
	after, err := json.Marshal(result)
	if err != nil || string(before) != string(after) {
		t.Fatal("projection mutated its source", err)
	}
	if len(projected.Samples) != 1 || projected.Samples[0].Matched == result.Samples[0].Matched || projected.Samples[0].Matched == nil || !*projected.Samples[0].Matched || projected.Samples[0].BodySHA256 != result.Samples[0].BodySHA256 || projected.HealthyControls != result.HealthyControls {
		t.Fatal("measurement was lost or aliased", projected)
	}
	projected.Samples[0].HTTPStatus = 201
	*projected.Samples[0].Matched = false
	if result.Samples[0].HTTPStatus != 500 || !*result.Samples[0].Matched {
		t.Fatal("projection mutation changed source")
	}
	result.Samples[0].ObservedMs = 99
	if projected.Samples[0].ObservedMs != 42 {
		t.Fatal("source mutation changed projection")
	}
}

func TestProjectAttemptResultRejectsInvalidOrPrivateMeasurements(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*model.ReproductionResult)
	}{
		{"foreign_run_count", func(r *model.ReproductionResult) { r.Runs = 4 }},
		{"negative_completed", func(r *model.ReproductionResult) { r.CompletedRuns = -1 }},
		{"too_many_completed", func(r *model.ReproductionResult) { r.CompletedRuns = 4 }},
		{"negative_matches", func(r *model.ReproductionResult) { r.MatchedRuns = -1 }},
		{"too_many_matches", func(r *model.ReproductionResult) { r.MatchedRuns = 4 }},
		{"negative_controls", func(r *model.ReproductionResult) { r.HealthyControls = -1 }},
		{"too_many_controls", func(r *model.ReproductionResult) { r.HealthyControls = 7 }},
		{"incomplete_negative", func(r *model.ReproductionResult) { r.CompletedRuns = 2 }},
		{"empty_positive", func(r *model.ReproductionResult) { r.Verdict = "confirmed" }},
		{"private_verdict", func(r *model.ReproductionResult) { r.Verdict = "PRIVATEVALUE" }},
		{"private_error", func(r *model.ReproductionResult) { r.ErrorCode = "PRIVATEVALUE" }},
		{"private_role", func(r *model.ReproductionResult) { r.Samples[0].Role = "PRIVATEVALUE" }},
		{"private_outcome", func(r *model.ReproductionResult) { r.Samples[0].Outcome = "PRIVATEVALUE" }},
		{"bad_sample_run", func(r *model.ReproductionResult) { r.Samples[0].Run = 0 }},
		{"bad_status", func(r *model.ReproductionResult) { r.Samples[0].HTTPStatus = 600 }},
		{"negative_duration", func(r *model.ReproductionResult) { r.Samples[0].ObservedMs = -1 }},
		{"long_duration", func(r *model.ReproductionResult) { r.Samples[0].ObservedMs = 24*60*60*1000 + 1 }},
		{"private_digest", func(r *model.ReproductionResult) { r.Samples[0].BodySHA256 = "PRIVATEVALUE" }},
		{"noncanonical_digest", func(r *model.ReproductionResult) { r.Samples[0].BodySHA256 = strings.Repeat("A", 64) }},
		{"too_many_samples", func(r *model.ReproductionResult) { r.Samples = make([]model.ReproductionSample, 129) }},
		{"oversized_result", func(r *model.ReproductionResult) {
			matched := true
			r.Samples = make([]model.ReproductionSample, 128)
			for i := range r.Samples {
				r.Samples[i] = model.ReproductionSample{Run: 1, Role: "control_before", Outcome: "transport_error", HTTPStatus: 599, ObservedMs: 24 * 60 * 60 * 1000, BodySHA256: strings.Repeat("a", 64), Matched: &matched}
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := model.ReproductionResult{Verdict: "not_reproduced", Runs: 3, CompletedRuns: 3,
				Samples: []model.ReproductionSample{{Run: 1, Role: "candidate", Outcome: "response", HTTPStatus: 200}}}
			test.change(&result)
			projected, err := projectAttemptResult(result, 3)
			if !errors.Is(err, contract.ErrInvalid) || !reflect.DeepEqual(projected, contract.AttemptResult{}) || strings.Contains(err.Error(), "PRIVATEVALUE") {
				t.Fatal("invalid measurement escaped safe boundary", projected, err)
			}
		})
	}
}

func TestProjectAttemptResultRejectsIncompleteAndFailedExecution(t *testing.T) {
	for _, result := range []model.ReproductionResult{
		{Verdict: "incomplete", Runs: 3, CompletedRuns: 1},
		{Verdict: "incomplete", Runs: 3, ErrorCode: "REPLAY_FAILED"},
		{Verdict: "incomplete", Runs: 3, ErrorCode: "CANCELED"},
		{Verdict: "incomplete", Runs: 3, ErrorCode: "STATISTICS_UNAVAILABLE"},
		{Verdict: "not_reproduced", Runs: 3, CompletedRuns: 3, ErrorCode: "REPLAY_FAILED"},
	} {
		projected, err := projectAttemptResult(result, 3)
		if !errors.Is(err, contract.ErrRoleUnavailable) || !reflect.DeepEqual(projected, contract.AttemptResult{}) {
			t.Fatal("execution failure became a detector result", projected, err)
		}
	}
	for _, runs := range []int{-1, 0, 1, 2, 21} {
		_, err := projectAttemptResult(model.ReproductionResult{Verdict: "not_reproduced", Runs: runs, CompletedRuns: runs}, runs)
		if !errors.Is(err, contract.ErrInvalid) {
			t.Fatal("unsupported immutable run count accepted", runs, err)
		}
	}
}
