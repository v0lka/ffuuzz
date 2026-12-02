package cli

import (
	"context"
	"net/http"
	"reflect"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"github.com/google/uuid"
)

func TestLiveTriageApprovedCredentialsReachOnlyAuthorizedOccurrence(t *testing.T) {
	for _, scenario := range []string{"approved", "revoked", "wrong_destination"} {
		t.Run(scenario, func(t *testing.T) {
			f := newAttemptE2EFixtureWithOptions(t, attemptE2EOptions{noAttempt: true, authenticated: true})
			f.transport = func(request *http.Request) (*http.Response, error) {
				if request.Header.Get("Authorization") != "PRIVATE_FIXTURE_AUTHORIZATION" || request.Header.Get("Cookie") != "session=PRIVATE_FIXTURE_COOKIE" {
					t.Error("approved credentials did not survive the prepared evaluator boundary")
				}
				status := http.StatusOK
				if request.URL.RawQuery == "trigger" {
					status = http.StatusInternalServerError
				}
				return attemptE2EResponse(request, status), nil
			}
			if scenario != "approved" {
				grant := []any{}
				targets := []any{map[string]any{"origin": "http://fixture.invalid", "allow_paths": []string{"/"}, "exclude_paths": []string{}, "methods": []string{"GET"}}}
				if scenario == "wrong_destination" {
					targets = append(targets, map[string]any{"origin": "http://other.invalid", "allow_paths": []string{"/"}, "exclude_paths": []string{}, "methods": []string{"GET"}})
					grant = append(grant, map[string]any{"ref": "session", "destinations": []string{"http://other.invalid"}, "headers": []string{"authorization", "cookie"}})
				}
				scope := rolePipelineJSON(t, map[string]any{"schema_version": 1, "targets": targets, "credentials": grant, "tools": map[string][]string{"triage": policy.ToolNames("triage")}, "redirects": "none"})
				ref := uuid.NewString()
				if err := f.service.PutSnapshot(context.Background(), contract.Snapshot{ID: ref, TaskID: f.task, Kind: "constraints", Content: scope, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
					t.Fatal(err)
				}
				view, err := f.service.Get(context.Background(), f.task)
				if err != nil {
					t.Fatal(err)
				}
				attemptE2EApprove(t, f, "credential-scope/"+scenario, ref, view.Document.Task.Limits.TargetAttempts)
			}
			_, bound := triageAttemptE2ETools(t, f)
			args := map[string]any{"finding_ref": f.source.FindingID, "run_ref": f.source.OccurrenceRunID, "runs": 3}
			first := triageAttemptReadTool(t, bound["reproduce_finding"], args)
			terminal := triageAttemptReadTool(t, bound["wait_reproduction_attempt"], map[string]any{"attempt_ref": first.AttemptRef, "wait_ms": 5000})
			if terminal.AttemptRef != first.AttemptRef || terminal.FindingRef != f.source.FindingID || terminal.RunRef != f.source.OccurrenceRunID || terminal.EvidenceRef != f.source.EvidenceID {
				t.Fatal("credential selection replaced accepted source identity", terminal)
			}
			if scenario == "approved" {
				if terminal.State != contract.AttemptCompleted || terminal.Result.Verdict != "reproduced" || terminal.Result.CompletedRuns != 3 || terminal.Result.MatchedRuns != 3 || terminal.Result.HealthyControls != 6 {
					t.Fatal("approved authenticated artifact was not reproduced", terminal)
				}
				attemptE2EAssertAccounting(t, f, 9)
			} else {
				if terminal.State != contract.AttemptFailed || terminal.Result.ErrorCode != "PERMISSION_DENIED" || terminal.Result.Verdict != "unknown" {
					t.Fatal("unauthorized credentials acquired target authority", terminal)
				}
				attemptE2EAssertUnspent(t, f)
			}
			again := triageAttemptReadTool(t, bound["reproduce_finding"], args)
			if !reflect.DeepEqual(terminal, again) {
				t.Fatal("credential-bound retry changed immutable history", terminal, again)
			}
			records, err := f.service.ListReproductionAttempts(context.Background(), f.task, contract.MaxTaskAttempts, 0)
			if err != nil || len(records) != 1 || records[0].ID != first.AttemptRef || records[0].Source != f.source {
				t.Fatal("credential-bound retry created another attempt", records, err)
			}
		})
	}
}
