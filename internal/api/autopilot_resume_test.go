package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
)

func TestAutopilotResumeUsesTypedReferenceWithoutCommandKey(t *testing.T) {
	calls := 0
	f := &autopilotAPIFixture{command: func(_ context.Context, kind, id, key string, body any) (contract.AutopilotCommandResult, error) {
		calls++
		req, ok := body.(contract.AutopilotResumeRequest)
		if kind != "resume" || id != autopilotTestID || key != "" || !ok || req.StartRef != autopilotTestReport || req.InstanceID != autopilotTestKey || req.ExecutionRevision != 5 || req.ExpectedRevision != 7 {
			t.Fatal("recovery changed its reference or acquired another command identity", kind, id, key, body)
		}
		return contract.AutopilotCommandResult{Accepted: true, Journaled: true, Receipt: &contract.AutopilotReceipt{TaskID: id, Kind: "task_started", Revision: 4, Seq: 4}}, nil
	}}
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Autopilot = f })
	body := `{"start_ref":"` + autopilotTestReport + `","instance_id":"` + autopilotTestKey + `","execution_revision":5,"expected_revision":7}`
	for range 2 {
		req := httptest.NewRequest("POST", "/api/v1/autopilot/tasks/"+autopilotTestID+"/resume", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		out := httptest.NewRecorder()
		s.router.ServeHTTP(out, req)
		if out.Code != 202 || out.Header().Get("Cache-Control") != "no-store" || out.Header().Get("Location") != "/api/v1/autopilot/tasks/"+autopilotTestID || !strings.Contains(out.Body.String(), `"kind":"task_started"`) {
			t.Fatal(out.Code, out.Header(), out.Body.String())
		}
	}
	if calls != 2 {
		t.Fatal("an accepted retry was swallowed by the transport")
	}
	for _, invalid := range []string{"null", "[]", `"text"`, `{"start_ref":null}`, `{"execution_revision":"5"}`, `{"execution_revision":5,"ExecutionRevision":6}`, `{"unknown":"secret"}`, body + `{}`, body + ` trailing`} {
		out := autopilotAPIRequest(s, "POST", "/"+autopilotTestID+"/resume", invalid)
		if out.Code != http.StatusBadRequest || strings.Contains(out.Body.String(), "secret") {
			t.Fatal("invalid recovery JSON reached application", invalid, out.Code, out.Body.String())
		}
	}
	if calls != 2 {
		t.Fatal("malformed recovery reached the application")
	}
}

func TestAutopilotSSEEmitsRuntimeFailureWithoutDurableRevisionChange(t *testing.T) {
	var calls atomic.Int32
	f := &autopilotAPIFixture{observe: func(ctx context.Context, _ string, _ int64) (*contract.AutopilotObservation, error) {
		n := calls.Add(1)
		if n > 2 {
			return nil, context.Canceled
		}
		execution := &contract.AutopilotExecution{InstanceID: autopilotTestKey, Revision: int64(n), State: contract.WorkspaceExecutionRunning, Phase: contract.WorkspacePhaseOrchestration}
		if n == 2 {
			execution.State = contract.WorkspaceExecutionPaused
			execution.Failure = &contract.AutopilotExecutionFailure{Code: "STORAGE_UNAVAILABLE", Message: "Task orchestration could not continue"}
			execution.Recovery = &contract.AutopilotRecovery{StartRef: autopilotTestReport}
		}
		return &contract.AutopilotObservation{Watermark: 8, Snapshot: contract.AutopilotSnapshot{
			Task: contract.AutopilotTask{ID: autopilotTestID, State: contract.Running, Revision: 7}, Watermark: 8, BudgetRevision: 9, Execution: execution}}, nil
	}}
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Autopilot = f })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	req := httptest.NewRequest("GET", "/api/v1/autopilot/tasks/"+autopilotTestID+"/stream", nil).WithContext(ctx)
	out := httptest.NewRecorder()
	s.router.ServeHTTP(out, req)
	frames := out.Body.String()
	if out.Code != 200 || strings.Count(frames, "event: snapshot") != 2 || !strings.Contains(frames, `"state":"paused"`) || !strings.Contains(frames, `"start_ref":"`+autopilotTestReport+`"`) {
		t.Fatal("runtime-only failure was not streamed", out.Code, frames)
	}
}
