package cli

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
)

type triageLifecycleAnswer struct {
	observation autopilot.PlannerObservation
	err         error
}

func triageLifecycleAwait(t *testing.T, signal <-chan struct{}, description string) {
	t.Helper()
	select {
	case <-signal:
	case <-time.After(5 * time.Second):
		t.Fatal(description)
	}
}

func triageLifecycleBody(f *triageAcceptanceFixture) *attemptE2EBlockingBody {
	body := &attemptE2EBlockingBody{started: make(chan struct{}), cancelled: make(chan struct{}), allowExit: make(chan struct{}), closed: make(chan struct{})}
	f.transport = func(request *http.Request) (*http.Response, error) {
		body.ctx = request.Context()
		response := attemptE2EResponse(request, http.StatusOK)
		response.Body = body
		return response, nil
	}
	return body
}

func triageLifecycleDelegation(t *testing.T, f *triageAcceptanceFixture, terminal bool) contract.Delegation {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		view, err := f.service.Get(context.Background(), f.task)
		if err != nil {
			t.Fatal(err)
		}
		for _, delegation := range view.Document.Delegations {
			if delegation.StepID == f.step && (!terminal || delegation.Status != "running") {
				return delegation
			}
		}
		select {
		case <-deadline.C:
			t.Fatal("Triage delegation did not reach its expected lifecycle state")
		case <-ticker.C:
		}
	}
}

func triageLifecycleAssertCancelledAttempt(t *testing.T, f *triageAcceptanceFixture, modelCalls int32) {
	t.Helper()
	records := triageAcceptanceRecords(t, f)
	if len(records) != 1 || records[0].State != contract.AttemptCancelled || records[0].Result.Verdict != "unknown" || records[0].Result.ErrorCode != "CANCELLED" || records[0].Result.CompletedRuns != 0 || len(records[0].Result.Samples) != 0 || !records[0].CancelRequested {
		t.Fatalf("interrupted target work became a conclusive observation: %#v", records)
	}
	triageAcceptanceAccounting(t, f, modelCalls, 1)
}

func TestLiveAutopilotTriageBackendFailureDrainsAcceptedHTTPWithoutReplay(t *testing.T) {
	triageLifecycleFailedRole(t, false)
}

func TestLiveAutopilotTriagePrematureReadyDrainsAcceptedHTTPWithoutCompletion(t *testing.T) {
	triageLifecycleFailedRole(t, true)
}

func triageLifecycleFailedRole(t *testing.T, prematureReady bool) {
	t.Helper()
	f := newTriageAcceptanceFixture(t)
	body := triageLifecycleBody(f)
	var rejected contract.RoleResult
	expectedCalls := int32(4)
	if prematureReady {
		expectedCalls = 6
	}
	release := sync.OnceFunc(func() { close(body.allowExit) })
	defer release()
	planner, calls := triageAcceptancePlanner(t, f, func(w http.ResponseWriter, r *http.Request, call int32, raw []byte) {
		switch call {
		case 1:
			triageAcceptanceReply(t, w, call, "delegate_role", map[string]any{"plan_version": 1, "step_id": f.step})
		case 2:
			triageAcceptanceReply(t, w, call, "reproduce_finding", map[string]any{"finding_ref": f.finding, "run_ref": f.run, "runs": 3})
		case 3:
			observation := triageAcceptanceObservation(t, raw)
			if observation.AttemptRef == "" {
				t.Error("native Triage did not receive its accepted attempt")
			}
			select {
			case <-body.started:
				if prematureReady {
					// Even complete owned references cannot prove a verdict while
					// the actual target response is still being read.
					result := triageAcceptanceResult(t, f, "ready", []string{observation.AttemptRef})
					rejected = result
					triageAcceptanceReply(t, w, call, "finish", result)
				} else {
					// Fail only after actual target response reading begins.
					http.Error(w, "PRIVATE_MODEL_FAILURE", http.StatusBadRequest)
				}
			case <-r.Context().Done():
				t.Error("model ended before target response work started")
			}
		case 4, 5, 6:
			if prematureReady && call < 6 {
				triageAcceptanceReply(t, w, call, "finish", rejected)
			} else if call == expectedCalls {
				triageAcceptanceReply(t, w, call, "finish", map[string]string{"answer": "Triage did not complete; its accepted work was stopped."})
			} else {
				t.Error("candidate correction exceeded its bounded interaction")
				w.WriteHeader(http.StatusBadRequest)
			}
		default:
			t.Error("failed Triage repeated inference")
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	request := autopilot.PlannerRequest{TaskID: f.task, Key: "triage-backend-failure"}
	done := make(chan triageLifecycleAnswer, 1)
	go func() {
		observation, err := planner.Run(ctx, request)
		done <- triageLifecycleAnswer{observation, err}
	}()
	triageLifecycleAwait(t, body.started, "Triage did not begin actual HTTP response work")
	triageLifecycleAwait(t, body.cancelled, "failed role did not cancel accepted HTTP response work")
	select {
	case answer := <-done:
		t.Fatalf("role completion preceded actual HTTP drain: %#v", answer)
	default:
	}
	if delegation := triageLifecycleDelegation(t, f, false); delegation.Status != "running" || delegation.Result != nil {
		t.Fatal("failed role hid active target ownership", delegation)
	}
	if records := triageAcceptanceRecords(t, f); len(records) != 1 || records[0].State.Terminal() || records[0].Result.Verdict != "unknown" {
		t.Fatal("blocked target work was published as finished", records)
	}
	release()
	select {
	case answer := <-done:
		if answer.err != nil || answer.observation.Status != "completed" || answer.observation.Failure != nil || calls.Load() != expectedCalls {
			t.Fatalf("Planner did not receive the failed role: %#v error=%v calls=%d", answer.observation, answer.err, calls.Load())
		}
	case <-ctx.Done():
		t.Fatal("failed role cleanup did not finish after HTTP exit")
	}
	delegation := triageLifecycleDelegation(t, f, true)
	if delegation.Status != "failed" || delegation.Result != nil || delegation.Failure == nil || delegation.CleanupPending {
		t.Fatal("failed execution did not retain a factual failed role", delegation)
	}
	if prematureReady && delegation.Failure.Code != "INVALID_ROLE_RESULT" {
		t.Fatal("premature ready lost its result validation failure", delegation)
	}
	triageLifecycleAwait(t, body.closed, "failed role did not close its HTTP response")
	triageLifecycleAssertCancelledAttempt(t, f, expectedCalls)
	if _, err := planner.Run(ctx, request); err != nil || calls.Load() != expectedCalls || f.sends.Load() != 1 {
		t.Fatal("repeated failed interaction restarted accepted work", err, calls.Load(), f.sends.Load())
	}
}

func TestLiveAutopilotTriageTaskStopCancelsModelAndHTTPWithoutLateReady(t *testing.T) {
	f := newTriageAcceptanceFixture(t)
	body := triageLifecycleBody(f)
	releaseBody := sync.OnceFunc(func() { close(body.allowExit) })
	defer releaseBody()
	modelEntered, modelCancelled, allowModel := make(chan struct{}), make(chan struct{}), make(chan struct{})
	releaseModel := sync.OnceFunc(func() { close(allowModel) })
	defer releaseModel()
	planner, calls := triageAcceptancePlanner(t, f, func(w http.ResponseWriter, r *http.Request, call int32, raw []byte) {
		switch call {
		case 1:
			triageAcceptanceReply(t, w, call, "delegate_role", map[string]any{"plan_version": 1, "step_id": f.step})
		case 2:
			triageAcceptanceReply(t, w, call, "reproduce_finding", map[string]any{"finding_ref": f.finding, "run_ref": f.run, "runs": 3})
		case 3:
			observation := triageAcceptanceObservation(t, raw)
			if observation.AttemptRef == "" {
				t.Error("native Triage did not receive its accepted attempt")
			}
			close(modelEntered)
			<-r.Context().Done()
			close(modelCancelled)
			<-allowModel
			// The provider can finish late, but Stop must keep this role from
			// publishing a candidate or issuing any further target work.
			result := triageAcceptanceResult(t, f, "ready", []string{observation.AttemptRef})
			triageAcceptanceReply(t, w, call, "finish", result)
		default:
			t.Error("Stop allowed another model call")
			w.WriteHeader(http.StatusBadRequest)
		}
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	request := autopilot.PlannerRequest{TaskID: f.task, Key: "triage-stop-model-and-http"}
	done := make(chan triageLifecycleAnswer, 1)
	go func() {
		observation, err := planner.Run(ctx, request)
		done <- triageLifecycleAnswer{observation, err}
	}()
	triageLifecycleAwait(t, modelEntered, "Triage did not begin its next model call")
	triageLifecycleAwait(t, body.started, "Triage did not begin concurrent HTTP response work")
	if stopped, err := f.service.Stop(ctx, f.command(t, "stop-triage-with-active-model-and-http")); err != nil || !stopped.Accepted {
		t.Fatal("task Stop was not accepted", stopped, err)
	}
	triageLifecycleAwait(t, modelCancelled, "Stop did not cancel the actual model request")
	triageLifecycleAwait(t, body.cancelled, "Stop did not cancel the actual HTTP response read")
	if delegation := triageLifecycleDelegation(t, f, false); delegation.Status == "completed" || delegation.Result != nil {
		t.Fatal("Stop allowed a completed Triage result while I/O remained active", delegation)
	}
	releaseBody()
	releaseModel()
	select {
	case answer := <-done:
		if answer.err != nil || answer.observation.Status != "interrupted" || answer.observation.Failure == nil || calls.Load() != 3 {
			t.Fatalf("Stop lost the interrupted Planner outcome: %#v error=%v calls=%d", answer.observation, answer.err, calls.Load())
		}
	case <-ctx.Done():
		t.Fatal("stopped Planner did not finish")
	}
	delegation := triageLifecycleDelegation(t, f, true)
	if delegation.Status != "cancelled" || delegation.Result != nil || delegation.Failure == nil || delegation.CleanupPending {
		t.Fatal("late model response replaced the cancelled role", delegation)
	}
	triageLifecycleAwait(t, body.closed, "Stop did not close its actual HTTP response")
	triageLifecycleAssertCancelledAttempt(t, f, 3)
	view, err := f.service.Get(ctx, f.task)
	if err != nil || !view.StopRequested || view.Document.Task.State == contract.Completed || view.Document.Steps[f.step].Status != "cancelled" {
		t.Fatal("Stop disappeared from durable task/step state", view, err)
	}
	if _, err := planner.Run(ctx, request); err != nil || calls.Load() != 3 || f.sends.Load() != 1 {
		t.Fatal("repeated stopped interaction restarted accepted work", err, calls.Load(), f.sends.Load())
	}
}
