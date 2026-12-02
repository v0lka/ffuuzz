package contract

import (
	"encoding/json"
	"testing"
)

func TestAttemptResultsSeparateExecutionFromDetectorVerdict(t *testing.T) {
	for _, test := range []struct {
		name   string
		state  AttemptState
		result AttemptResult
		valid  bool
	}{
		{"positive", AttemptCompleted, AttemptResult{Verdict: "reproduced", CompletionReason: "completed", Runs: 3, CompletedRuns: 3, MatchedRuns: 2}, true},
		{"negative", AttemptCompleted, AttemptResult{Verdict: "not_reproduced", CompletionReason: "completed", Runs: 3, CompletedRuns: 3}, true},
		{"cancelunknown", AttemptCancelled, AttemptResult{Verdict: "unknown", CompletionReason: "cancelled", Runs: 3, CompletedRuns: 1}, true},
		{"cancelnegative", AttemptCancelled, AttemptResult{Verdict: "not_reproduced", CompletionReason: "cancelled", Runs: 3}, false},
		{"incompletenegative", AttemptCompleted, AttemptResult{Verdict: "not_reproduced", CompletionReason: "completed", Runs: 3, CompletedRuns: 2}, false},
		{"impossiblecounts", AttemptCompleted, AttemptResult{Verdict: "reproduced", CompletionReason: "completed", Runs: 3, CompletedRuns: 3, MatchedRuns: 4}, false},
		{"rawerror", AttemptFailed, AttemptResult{Verdict: "unknown", CompletionReason: "failed", Runs: 3, ErrorCode: "URL contains secret"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := ValidAttemptResult(test.state, 3, test.result); got != test.valid {
				t.Fatalf("valid=%v wanted%v", got, test.valid)
			}
		})
	}
}

func TestAttemptResultDetectorReasonIsFiniteAndIndependentFromExecution(t *testing.T) {
	for _, test := range []struct {
		name, reason string
		state        AttemptState
		verdict      string
		valid        bool
	}{
		{"legacy", "", AttemptCompleted, "inconclusive", true},
		{"unstable", "unstable_control", AttemptCompleted, "inconclusive", true},
		{"baseline", "baseline_server_error", AttemptCompleted, "inconclusive", true},
		{"limit", "comparison_limit", AttemptCompleted, "inconclusive", true},
		{"private", "PRIVATEVALUE", AttemptCompleted, "inconclusive", false},
		{"other_verdict", "incomplete", AttemptCompleted, "inconclusive", false},
		{"positive", "unstable_control", AttemptCompleted, "reproduced", false},
		{"negative", "unstable_control", AttemptCompleted, "not_reproduced", false},
		{"cancelled", "unstable_control", AttemptCancelled, "unknown", false},
		{"failed", "unstable_control", AttemptFailed, "unknown", false},
		{"interrupted", "unstable_control", AttemptInterrupted, "unknown", false},
		{"reserved", "unstable_control", AttemptReserved, "unknown", false},
		{"running", "unstable_control", AttemptRunning, "unknown", false},
		{"unknown", "unstable_control", AttemptUnknown, "unknown", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			result := AttemptResult{Verdict: test.verdict, CompletionReason: "completed", DetectorReason: test.reason, Runs: 3, CompletedRuns: 3, MatchedRuns: 1}
			switch test.state {
			case AttemptCancelled:
				result.CompletionReason = "cancelled"
			case AttemptFailed:
				result.CompletionReason = "failed"
			case AttemptInterrupted:
				result.CompletionReason = "process_interrupted"
			case AttemptReserved, AttemptRunning, AttemptUnknown:
				result.CompletionReason = ""
			}
			if got := ValidAttemptResult(test.state, 3, result); got != test.valid {
				t.Fatalf("valid=%v wanted %v", got, test.valid)
			}
		})
	}
}

func TestAttemptResultHistoricalEncodingOmitsDetectorReason(t *testing.T) {
	const historical = `{"verdict":"inconclusive","completion_reason":"completed","runs":3,"completed_runs":1,"matched_runs":0,"healthy_controls":0}`
	var result AttemptResult
	if err := json.Unmarshal([]byte(historical), &result); err != nil {
		t.Fatal(err)
	}
	if !ValidAttemptResult(AttemptCompleted, 3, result) {
		t.Fatal("historical inconclusive result became invalid")
	}
	raw, err := json.Marshal(result)
	if err != nil || string(raw) != historical {
		t.Fatal("historical receipt encoding changed", string(raw), err)
	}
}
