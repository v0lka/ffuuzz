package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	plannersdk "ffuuzz/internal/autopilot/planner"
)

const autopilotTestID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
const autopilotTestKey = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
const autopilotTestReport = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"

type autopilotAPIFixture struct {
	AutopilotWorkspace
	list     func(context.Context, int, int) ([]contract.AutopilotTask, error)
	get      func(context.Context, string) (*contract.AutopilotSnapshot, error)
	observe  func(context.Context, string, int64) (*contract.AutopilotObservation, error)
	command  func(context.Context, string, string, string, any) (contract.AutopilotCommandResult, error)
	report   func(context.Context, string, string) (*contract.TaskReport, error)
	manifest func(context.Context, string, string, int, int) ([]contract.ReportFinding, int, error)
	export   func(context.Context, string, string) ([]byte, error)
	attempt  func(context.Context, string, string) (*contract.ReportAttempt, error)
}

func (f *autopilotAPIFixture) List(ctx context.Context, limit, offset int) ([]contract.AutopilotTask, error) {
	return f.list(ctx, limit, offset)
}
func (f *autopilotAPIFixture) Get(ctx context.Context, id string) (*contract.AutopilotSnapshot, error) {
	return f.get(ctx, id)
}
func (f *autopilotAPIFixture) Observe(ctx context.Context, id string, after int64) (*contract.AutopilotObservation, error) {
	return f.observe(ctx, id, after)
}
func (f *autopilotAPIFixture) Create(ctx context.Context, key string, req contract.AutopilotCreateRequest) (contract.AutopilotCommandResult, error) {
	return f.command(ctx, "create", "", key, req)
}
func (f *autopilotAPIFixture) Configure(ctx context.Context, id, key string, req contract.AutopilotConfigureRequest) (contract.AutopilotCommandResult, error) {
	return f.command(ctx, "configure", id, key, req)
}
func (f *autopilotAPIFixture) Plan(ctx context.Context, id, key string) (contract.AutopilotCommandResult, error) {
	return f.command(ctx, "plan", id, key, nil)
}
func (f *autopilotAPIFixture) Start(ctx context.Context, id, key string, req contract.AutopilotStartRequest) (contract.AutopilotCommandResult, error) {
	return f.command(ctx, "start", id, key, req)
}
func (f *autopilotAPIFixture) Resume(ctx context.Context, id string, req contract.AutopilotResumeRequest) (contract.AutopilotCommandResult, error) {
	return f.command(ctx, "resume", id, "", req)
}
func (f *autopilotAPIFixture) Stop(ctx context.Context, id, key string) (contract.AutopilotCommandResult, error) {
	return f.command(ctx, "stop", id, key, nil)
}
func (f *autopilotAPIFixture) Message(ctx context.Context, id, key string, req contract.AutopilotMessageRequest) (contract.AutopilotCommandResult, error) {
	return f.command(ctx, "messages", id, key, req)
}
func (f *autopilotAPIFixture) Answer(ctx context.Context, id, key string, req contract.AutopilotAnswerRequest) (contract.AutopilotCommandResult, error) {
	return f.command(ctx, "answers", id, key, req)
}
func (f *autopilotAPIFixture) Continue(ctx context.Context, id, step, key string, req contract.AutopilotContinueRequest) (contract.AutopilotCommandResult, error) {
	return f.command(ctx, "steps/"+step+"/continue", id, key, req)
}
func (f *autopilotAPIFixture) Report(ctx context.Context, id, report string) (*contract.TaskReport, error) {
	return f.report(ctx, id, report)
}
func (f *autopilotAPIFixture) Manifest(ctx context.Context, id, report string, limit, offset int) ([]contract.ReportFinding, int, error) {
	return f.manifest(ctx, id, report, limit, offset)
}
func (f *autopilotAPIFixture) Export(ctx context.Context, id, report string) ([]byte, error) {
	return f.export(ctx, id, report)
}
func (f *autopilotAPIFixture) Attempt(ctx context.Context, id, attempt string) (*contract.ReportAttempt, error) {
	return f.attempt(ctx, id, attempt)
}

func autopilotAPIRequest(s *Server, method, path, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "/api/v1/autopilot/tasks"+path, strings.NewReader(body))
	request.Header.Set("Idempotency-Key", autopilotTestKey)
	request.Header.Set("Content-Type", "application/json")
	out := httptest.NewRecorder()
	s.router.ServeHTTP(out, request)
	return out
}

func TestAutopilotAPICommandReceiptsAndStopWithoutRevision(t *testing.T) {
	for _, item := range []struct {
		kind, path, body string
		status           int
	}{
		{"create", "", `{"goal":"goal","backend_id":"local"}`, 201},
		{"configure", "/" + autopilotTestID + "/configure", `{"expected_revision":7,"recording_ids":[],"scope":{"targets":[],"credentials":[],"redirects":"none","allow_fuzzing":false,"allow_reproduction":false}}`, 202},
		{"plan", "/" + autopilotTestID + "/plan", "", 202},
		{"start", "/" + autopilotTestID + "/start", `{"expected_revision":7,"plan_version":2,"constraints_ref":"` + autopilotTestReport + `"}`, 202},
		{"stop", "/" + autopilotTestID + "/stop", "", 202},
		{"messages", "/" + autopilotTestID + "/messages", `{"expected_revision":7,"text":"next"}`, 202},
		{"answers", "/" + autopilotTestID + "/answers", `{"expected_revision":7,"question_id":"` + autopilotTestReport + `","text":"answer"}`, 202},
	} {
		t.Run(item.kind, func(t *testing.T) {
			calls := 0
			f := &autopilotAPIFixture{command: func(_ context.Context, kind, id, key string, request any) (contract.AutopilotCommandResult, error) {
				calls++
				if kind != item.kind || key != autopilotTestKey || item.kind != "create" && id != autopilotTestID {
					t.Fatal("command identity changed", kind, id, key)
				}
				if item.kind == "stop" && request != nil {
					t.Fatal("Stop acquired an unnecessary revision dependency")
				}
				return contract.AutopilotCommandResult{Accepted: true, Journaled: item.kind != "stop", Receipt: &contract.AutopilotReceipt{TaskID: autopilotTestID, Kind: kind, Revision: 8, Seq: 12}}, nil
			}}
			s := newTestServer(t, func(cfg *testServerConfig) { cfg.Autopilot = f })
			for i := 0; i < 2; i++ {
				out := autopilotAPIRequest(s, "POST", item.path, item.body)
				if out.Code != item.status || out.Header().Get("Location") != "/api/v1/autopilot/tasks/"+autopilotTestID || !strings.Contains(out.Body.String(), `"accepted":true`) || out.Header().Get("Cache-Control") != "no-store" {
					t.Fatal(out.Code, out.Header(), out.Body.String())
				}
			}
			if calls != 2 {
				t.Fatal("transport must preserve the original command identity for application deduplication", calls)
			}
		})
	}
}

func TestAutopilotAPIStrictAuthorityCommands(t *testing.T) {
	calls := 0
	f := &autopilotAPIFixture{command: func(context.Context, string, string, string, any) (contract.AutopilotCommandResult, error) {
		calls++
		return contract.AutopilotCommandResult{}, nil
	}}
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Autopilot = f })
	for _, body := range []string{
		`null`, `[]`, `"value"`, `{"goal":"first","goal":"second"}`, `{"goal":"first","Goal":"second"}`,
		`{"backend_id":null}`, `{"limits":{"tokens":3,"tokens":4}}`, `{"limits":{"Tokens":3}}`, `{"secret":"value"}`,
		`{"goal":"ok"} {}`, `{"goal":"ok"} trailing`, `{"goal":"` + strings.Repeat("x", maxAutopilotRequestBytes) + `"}`,
	} {
		out := autopilotAPIRequest(s, "POST", "", body)
		if out.Code != http.StatusBadRequest && out.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("invalid authority JSON accepted: status=%d body=%s", out.Code, out.Body.String())
		}
	}
	for _, path := range []string{"plan", "stop"} {
		out := autopilotAPIRequest(s, "POST", "/"+autopilotTestID+"/"+path, `{}`)
		if out.Code != http.StatusBadRequest {
			t.Fatal(path, out.Code, out.Body.String())
		}
	}
	for _, keys := range [][]string{nil, {"not-a-uuid"}, {strings.ToUpper(autopilotTestKey)}, {autopilotTestKey, autopilotTestKey}} {
		request := httptest.NewRequest("POST", "/api/v1/autopilot/tasks/"+autopilotTestID+"/stop", nil)
		for _, key := range keys {
			request.Header.Add("Idempotency-Key", key)
		}
		out := httptest.NewRecorder()
		s.router.ServeHTTP(out, request)
		if out.Code != http.StatusBadRequest {
			t.Fatal("ambiguous key accepted", keys, out.Code)
		}
	}
	if calls != 0 {
		t.Fatal("invalid authority reached application", calls)
	}
}

func TestAutopilotAPIQueriesReportsAndPrivateErrors(t *testing.T) {
	f := &autopilotAPIFixture{
		list: func(_ context.Context, limit, offset int) ([]contract.AutopilotTask, error) {
			if limit != 5 || offset != 7 {
				t.Fatal(limit, offset)
			}
			return nil, nil
		},
		get: func(context.Context, string) (*contract.AutopilotSnapshot, error) {
			return nil, errors.New("private SQL and path")
		},
		command: func(context.Context, string, string, string, any) (contract.AutopilotCommandResult, error) {
			return contract.AutopilotCommandResult{}, fmt.Errorf("private model: %w", plannersdk.ErrWaitingUser)
		},
		manifest: func(_ context.Context, task, report string, limit, offset int) ([]contract.ReportFinding, int, error) {
			if task != autopilotTestID || report != autopilotTestReport || limit != 3 || offset != 1 {
				t.Fatal(task, report, limit, offset)
			}
			return nil, 0, nil
		},
		export: func(context.Context, string, string) ([]byte, error) {
			return []byte(`{"kind":"task_report_export"}`), nil
		},
	}
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Autopilot = f })
	for _, tc := range []struct {
		path, contains string
		status         int
	}{
		{"?limit=5&offset=7", "", 204},
		{"/" + autopilotTestID, "AUTOPILOT_FAILED", 500},
		{"/" + autopilotTestID + "/reports/" + autopilotTestReport + "/manifest?limit=3&offset=1", `"findings":[]`, 200},
		{"/" + autopilotTestID + "/reports/" + autopilotTestReport + "/export", `"kind":"task_report_export"`, 200},
	} {
		out := autopilotAPIRequest(s, "GET", tc.path, "")
		if out.Code != tc.status || !strings.Contains(out.Body.String(), tc.contains) || strings.Contains(out.Body.String(), "private") {
			t.Fatal(out.Code, out.Body.String())
		}
		if strings.Contains(tc.path, "/export") && !strings.Contains(out.Header().Get("Content-Disposition"), "attachment;") {
			t.Fatal("report export is not an attachment")
		}
	}
	out := autopilotAPIRequest(s, "POST", "/"+autopilotTestID+"/plan", "")
	if out.Code != 409 || !strings.Contains(out.Body.String(), "WAITING_USER") || strings.Contains(out.Body.String(), "private") {
		t.Fatal(out.Code, out.Body.String())
	}
}

func TestAutopilotAPICursorsAndDisabledCapability(t *testing.T) {
	calls := 0
	f := &autopilotAPIFixture{observe: func(_ context.Context, id string, after int64) (*contract.AutopilotObservation, error) {
		calls++
		if id != autopilotTestID || after != 12 {
			t.Fatal(id, after)
		}
		return &contract.AutopilotObservation{Watermark: 15, Reset: true, Events: []contract.Event{}, Snapshot: contract.AutopilotSnapshot{Watermark: 15, Task: contract.AutopilotTask{ID: id, State: contract.Interrupted}}}, nil
	}}
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Autopilot = f })
	for _, after := range []string{"-1", "", "01", "+1", "x", "9223372036854775808", "1&after=2"} {
		out := autopilotAPIRequest(s, "GET", "/"+autopilotTestID+"/events?after="+after, "")
		if out.Code != 400 {
			t.Fatal(after, out.Code, out.Body.String())
		}
	}
	out := autopilotAPIRequest(s, "GET", "/"+autopilotTestID+"/events?after=12", "")
	if out.Code != 200 || calls != 1 || !strings.Contains(out.Body.String(), `"reset":true`) {
		t.Fatal(out.Code, out.Body.String(), calls)
	}
	disabled := newTestServer(t)
	out = autopilotAPIRequest(disabled, "GET", "/"+autopilotTestID, "")
	if out.Code != 503 || !strings.Contains(out.Body.String(), "AUTOPILOT_UNAVAILABLE") {
		t.Fatal(out.Code, out.Body.String())
	}
}

func TestAutopilotAPIStreamResetAndSameWatermarkStop(t *testing.T) {
	var calls atomic.Int32
	f := &autopilotAPIFixture{observe: func(ctx context.Context, id string, after int64) (*contract.AutopilotObservation, error) {
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 2*time.Second {
			t.Error("observer read has no bounded server deadline")
		}
		call := calls.Add(1)
		if call == 1 && after != 99 || call > 1 && after != 4 {
			t.Error("cursor changed", call, after)
		}
		state := contract.Running
		if call == 3 {
			state = contract.Cancelled
		}
		return &contract.AutopilotObservation{Watermark: 4, Reset: call == 1, Events: []contract.Event{}, Snapshot: contract.AutopilotSnapshot{Task: contract.AutopilotTask{ID: id, Revision: 4, State: state}, Watermark: 4, StopRequested: call > 1}}, nil
	}}
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Autopilot = f })
	out := autopilotAPIRequest(s, "GET", "/"+autopilotTestID+"/stream?after=99", "")
	if out.Code != 200 || calls.Load() != 3 || len(s.streamSlots) != 0 || !strings.Contains(out.Body.String(), "event: reset") || strings.Count(out.Body.String(), "id: 4\n") != 3 || !strings.Contains(out.Body.String(), `"stop_requested":true`) {
		t.Fatal(out.Code, calls.Load(), len(s.streamSlots), out.Body.String())
	}
	frames := strings.Split(out.Body.String(), "\n\n")
	for _, frame := range frames {
		for _, line := range strings.Split(frame, "\n") {
			if strings.HasPrefix(line, "data: ") && !json.Valid([]byte(strings.TrimPrefix(line, "data: "))) {
				t.Fatal("invalid event JSON", line)
			}
		}
	}
}

func TestAutopilotAPIStreamPreflightAndObserverLimit(t *testing.T) {
	var calls atomic.Int32
	f := &autopilotAPIFixture{observe: func(context.Context, string, int64) (*contract.AutopilotObservation, error) {
		calls.Add(1)
		return nil, contract.ErrNotFound
	}}
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Autopilot = f })
	out := autopilotAPIRequest(s, "GET", "/"+autopilotTestID+"/stream", "")
	if out.Code != 404 || strings.Contains(out.Header().Get("Content-Type"), "text/event-stream") || len(s.streamSlots) != 0 {
		t.Fatal(out.Code, out.Header(), out.Body.String())
	}
	for i := 0; i < cap(s.streamSlots); i++ {
		s.streamSlots <- struct{}{}
	}
	out = autopilotAPIRequest(s, "GET", "/"+autopilotTestID+"/stream", "")
	if out.Code != 429 || calls.Load() != 1 {
		t.Fatal("capacity rejection reached application", out.Code, calls.Load())
	}
}
