package model

import "testing"

func TestJobStateTransitions(t *testing.T) {
	states := []JobState{JobQueued, JobRunning, JobCompleted, JobSucceeded, JobPartial, JobFailed, JobSkipped, JobCancelled, JobInterrupted, "", "unknown"}
	for _, from := range states {
		active := from == JobQueued || from == JobRunning
		terminal := from != "" && from != "unknown" && !active
		if from.Active() != active || from.Terminal() != terminal || from.Valid() != (active || terminal) {
			t.Fatalf("classification of %q", from)
		}
		for _, to := range states {
			allowed := map[JobState][]JobState{
				JobQueued:  {JobRunning, JobCompleted, JobSucceeded, JobPartial, JobFailed, JobSkipped, JobCancelled, JobInterrupted},
				JobRunning: {JobCompleted, JobSucceeded, JobPartial, JobFailed, JobSkipped, JobCancelled, JobInterrupted},
			}
			want := false
			for _, target := range allowed[from] {
				want = want || target == to
			}
			if got := from.CanTransitionTo(to); got != want {
				t.Errorf("%q -> %q: got %v, want %v", from, to, got, want)
			}
		}
	}
}

func TestAnalysisCompletionPriority(t *testing.T) {
	tests := []struct {
		name string
		job  AnalysisJob
		want string
	}{
		{"empty", AnalysisJob{}, "completed"},
		{"success", AnalysisJob{Succeeded: 2}, "completed"},
		{"only skipped", AnalysisJob{Skipped: 2}, "completed"},
		{"failure with skips", AnalysisJob{Failed: 1, Skipped: 1}, "failed"},
		{"mixed", AnalysisJob{Failed: 1, Succeeded: 1}, "partial"},
		{"cancel beats mixed", AnalysisJob{Cancelled: 1, Failed: 1, Succeeded: 1}, "cancelled"},
		{"interrupt beats cancel", AnalysisJob{Interrupted: 1, Cancelled: 1}, "interrupted"},
		{"first stop wins", AnalysisJob{StopReason: "cancelled", Interrupted: 1}, "cancelled"},
		{"queued blocks stop", AnalysisJob{Queued: 1, StopReason: "cancelled"}, ""},
		{"running blocks stop", AnalysisJob{Running: 1, StopReason: "interrupted"}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.job.CompletionStatus(); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
	for _, status := range []string{"queued", "running", "completed", "partial", "failed", "cancelled", "interrupted", "", "unknown"} {
		j := AnalysisJob{Status: status}
		if j.Terminal() != (status != "queued" && status != "running") {
			t.Fatalf("dispatch gate for %q", status)
		}
		for _, target := range []string{"queued", "running", "completed", "partial", "succeeded", "failed", "skipped", "cancelled", "interrupted", "", "unknown"} {
			want := (status == "queued" || status == "running") && (target == "succeeded" || target == "failed" || target == "skipped" || target == "cancelled" || target == "interrupted")
			if (AnalysisJobItem{Status: status}).CanFinishAs(target) != want {
				t.Errorf("item %q -> %q", status, target)
			}
		}
	}
}

func TestAnalysisBatchOutcome(t *testing.T) {
	tests := []struct {
		status, code, stop, want string
		unknown                  bool
	}{
		{"succeeded", "", "", "succeeded", false},
		{"succeeded", "", "cancelled", "succeeded", false},
		{"failed", "CANCELED", "", "interrupted", true},
		{"failed", "CANCELED", "cancelled", "cancelled", true},
		{"failed", "TIMEOUT", "", "failed", true},
		{"failed", "OPERATION_FAILED", "interrupted", "interrupted", true},
		{"failed", "LLM_EMPTY", "", "failed", false},
		{"failed", "LLM_EMPTY", "cancelled", "cancelled", false},
	}
	for _, tc := range tests {
		r := AnalysisRun{Status: tc.status, ErrorCode: tc.code}
		got, unknown := r.BatchResult(tc.stop)
		if got != tc.want || unknown != tc.unknown {
			t.Errorf("%+v: got %q/%v", tc, got, unknown)
		}
	}
}
