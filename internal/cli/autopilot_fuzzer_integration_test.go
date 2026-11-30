package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/recon"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/config"
	"ffuuzz/internal/corpus"
	"ffuuzz/internal/db"
	"ffuuzz/internal/engine"
	"ffuuzz/internal/llm"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

// The real SQL/application/engine chain receives a scripted OpenAI-compatible
// model. Only the target and model servers are fixtures; neither role tools nor
// execution/storage observations are replaced.
func TestLiveAutopilotFuzzerFrozenInputsExactRunAndTaskBudgets(t *testing.T) {
	for _, kind := range []model.RecordingKind{model.RecordingScenario, model.RecordingIndependent} {
		t.Run(string(kind), func(t *testing.T) { liveAutopilotFuzzer(t, kind, false) })
	}
}

func TestLiveAutopilotRunStartedKeepsRealHTTPBodyUntilTaskStop(t *testing.T) {
	liveAutopilotFuzzer(t, model.RecordingScenario, true)
}

func liveAutopilotFuzzer(t *testing.T, kind model.RecordingKind, early bool) {
	t.Helper()
	dsn := os.Getenv("FFUUZZ_FIX_TEST_DSN")
	if dsn == "" {
		if os.Getenv("FFUUZZ_REQUIRE_DB_TESTS") == "1" {
			t.Fatal("disposable PostgreSQL configuration required")
		}
		t.Skip("disposable PostgreSQL required")
	}
	parsed, err := url.Parse(dsn)
	if err != nil || parsed.Hostname() != "127.0.0.1" || parsed.Path != "/ffuuzz_fixes_acceptance" {
		t.Fatal("dedicated local acceptance database required")
	}
	database, err := db.Open(dsn, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	service, err := autopilot.New(db.NewAutopilotStore(database.DB), func(context.Context) error { return nil })
	if err != nil {
		_ = database.Close()
		t.Fatal(err)
	}
	recordings, campaigns := database.NewRecordingStore(zerolog.Nop()), db.NewCampaignStore(database.DB, zerolog.Nop())
	findings, artifacts := database.NewFindingStore(zerolog.Nop()), db.NewArtifactStore(database.DB, zerolog.Nop())
	artifactDir := t.TempDir()
	eng := engine.NewEngine(campaigns, findings, artifacts, corpus.NewManager(recordings, zerolog.Nop()), artifactDir, zerolog.Nop())
	ops, err := operations.New(operations.Config{Recordings: recordings, Campaigns: campaigns, Runs: campaigns, Findings: findings, Artifacts: artifacts, Runner: eng, ArtifactDir: artifactDir, Ledger: db.NewOperationStore(database.DB), StopCampaigns: database, RunControls: database.NewRunControlStore(), CancelRun: func(control model.RunControl) { eng.CancelRun(control.ResourceID, control.RunID) }})
	if err != nil {
		_ = service.Close(context.Background())
		_ = database.Close()
		t.Fatal(err)
	}
	var taskID, campaignID string
	recordingID := uuid.NewString()
	t.Cleanup(func() {
		cleanup, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		for _, close := range []func(context.Context) error{ops.Close, eng.StopAll, service.Close} {
			if err := close(cleanup); err != nil {
				t.Error(err)
			}
		}
		if campaignID == "" && taskID != "" {
			var raw []byte
			if err := database.DB.Get(&raw, `SELECT document FROM autopilot_tasks WHERE id=$1`, taskID); err == nil {
				var doc contract.Document
				if json.Unmarshal(raw, &doc) == nil {
					for _, state := range doc.FuzzerSteps {
						campaignID = state.CampaignID
					}
				}
			}
		}
		for _, cleanup := range []struct{ query, id string }{{`DELETE FROM findings WHERE campaign_id=$1`, campaignID}, {`DELETE FROM campaigns WHERE id=$1`, campaignID}, {`DELETE FROM operation_requests WHERE resource_id=$1`, campaignID}, {`DELETE FROM autopilot_tasks WHERE id=$1`, taskID}, {`DELETE FROM recordings WHERE id=$1`, recordingID}} {
			if cleanup.id != "" {
				if _, err := database.DB.Exec(cleanup.query, cleanup.id); err != nil {
					t.Error(err)
				}
			}
		}
		if err := database.Close(); err != nil {
			t.Error(err)
		}
	})
	type observedRequest struct{ path, query, header, body string }
	var mu sync.Mutex
	requests := []observedRequest{}
	requestEntered, requestCanceled := make(chan struct{}), make(chan struct{})
	var enteredOnce, canceledOnce sync.Once
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, readErr := io.ReadAll(r.Body)
		if readErr != nil {
			t.Error(readErr)
		}
		mu.Lock()
		requests = append(requests, observedRequest{r.URL.Path, r.URL.RawQuery, r.Header.Get("X-Capture"), string(body)})
		mu.Unlock()
		if early {
			// Keep a real response body open beyond the child and Planner finish.
			// Task Stop must cancel its transport and release the HTTP permit.
			w.WriteHeader(http.StatusOK)
			if _, err := io.WriteString(w, "partial-response"); err != nil {
				t.Error(err)
			}
			w.(http.Flusher).Flush()
			enteredOnce.Do(func() { close(requestEntered) })
			<-r.Context().Done()
			canceledOnce.Do(func() { close(requestCanceled) })
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer target.Close()
	targetURL, _ := url.Parse(target.URL)
	_, portString, _ := net.SplitHostPort(targetURL.Host)
	port, _ := strconv.Atoi(portString)
	session := model.RecordingSession{ID: recordingID, SchemaVersion: 1, Kind: kind, CreatedAt: time.Now(), Target: model.TargetInfo{Scheme: "http", Host: "127.0.0.1", Port: port}, Entries: []model.Exchange{}}
	for _, path := range []string{"/setup/RAW_SOURCE_PATH", "/target/RAW_SOURCE_PATH", "/after/RAW_SOURCE_PATH"} {
		session.Entries = append(session.Entries, model.Exchange{RequestID: "ARBITRARY_PRIVATE_CAPTURE", StartedAt: time.Now(), Request: model.RequestData{Method: "POST", Path: path, Query: "baseline=CAPTURED_PRIVATE_QUERY", Headers: map[string][]string{"Content-Type": {"application/json"}, "X-Capture": {"CAPTURED_PRIVATE_HEADER"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"private":"CAPTURED_PRIVATE_BODY"}`))}, Response: model.ResponseData{Status: 204}})
	}
	if _, err := recordings.Upsert(ctx, session); err != nil {
		t.Fatal(err)
	}
	created, err := service.Create(ctx, autopilot.CreateRequest{Key: uuid.NewString(), Goal: "Exercise one explicitly selected local operation", BackendID: "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	taskID = created.TaskID
	constraintsID := uuid.NewString()
	constraintsRaw := rolePipelineJSON(t, map[string]any{"schema_version": 1, "targets": []any{map[string]any{"origin": target.URL, "allow_paths": []string{"/"}, "exclude_paths": []string{}, "methods": []string{"POST"}}}, "credentials": []any{}, "tools": map[string][]string{"fuzzer": policy.ToolNames("fuzzer"), "planner": policy.ToolNames("planner")}, "redirects": "none"})
	if err := service.PutSnapshot(ctx, contract.Snapshot{ID: constraintsID, TaskID: taskID, Kind: "constraints", Content: constraintsRaw, ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	inventoryID, err := autopilotImportInputs(ctx, service, recordings, taskID, constraintsID, []string{recordingID}, time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	inventory, err := service.GetSnapshot(ctx, taskID, inventoryID)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := recon.ParseManifest(inventory.Content)
	if err != nil {
		t.Fatal(err)
	}
	selectedOperation := manifest.Exchanges[1].OperationID
	command := func(key string) autopilot.Command {
		view, readErr := service.Get(ctx, taskID)
		if readErr != nil {
			t.Fatal(readErr)
		}
		return autopilot.Command{TaskID: taskID, Key: key, ExpectedRevision: view.Document.Task.Revision}
	}
	if _, err := service.SelectInputs(ctx, autopilot.SelectInputsRequest{Command: command("selection"), InputRefs: []string{inventoryID}, ConstraintsRef: constraintsID}); err != nil {
		t.Fatal(err)
	}
	stepID := uuid.NewString()
	condition := "run_terminal"
	childSummary := "Exact selected run finished"
	maxTests := 2
	if early {
		condition = "run_started"
		childSummary = "Exact selected run started"
		// Leave the accepted run active even if initial random mutations are
		// skipped before sending. The first actual response blocks until Stop.
		maxTests = 1000
	}
	step := contract.Step{ID: stepID, Role: "fuzzer", Objective: "Fuzz the selected target operation", Input: rolePipelineJSON(t, contract.PlanStepInput{InputSources: []contract.InputBinding{{Kind: "snapshot", ID: inventoryID}}, CompletionCondition: condition}), DependsOn: []string{}, Required: true}
	if _, err := service.ProposePlan(ctx, autopilot.PutPlanRequest{Command: command("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: constraintsID, Steps: []contract.Step{step}}}); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Start(ctx, autopilot.StartRequest{Command: command("start"), PlanVersion: 1, ConstraintsRef: constraintsID}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.ExecContext(ctx, `UPDATE exchanges SET req_path='/MUTATED_SOURCE',req_body_b64='TVVUQVRFRA==' WHERE recording_id=$1`, recordingID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.DB.ExecContext(ctx, `DELETE FROM recordings WHERE id=$1`, recordingID); err != nil {
		t.Fatal(err)
	}
	var modelCalls, plannerCalls, childCalls atomic.Int32
	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, readErr := io.ReadAll(r.Body)
		if readErr != nil {
			t.Error(readErr)
		}
		for _, secret := range []string{"CAPTURED_PRIVATE", "RAW_SOURCE_PATH", "ARBITRARY_PRIVATE_CAPTURE", "MUTATED_SOURCE"} {
			if strings.Contains(string(raw), secret) {
				t.Error("private source leaked to model", secret)
			}
		}
		call := modelCalls.Add(1)
		var request struct {
			Tools []struct {
				Function struct {
					Name string `json:"name"`
				} `json:"function"`
			} `json:"tools"`
		}
		if json.Unmarshal(raw, &request) != nil {
			t.Error("invalid model request")
			w.WriteHeader(500)
			return
		}
		isPlanner := false
		for _, tool := range request.Tools {
			isPlanner = isPlanner || tool.Function.Name == "delegate_role"
		}
		name, arguments := "get_mutation_catalog", json.RawMessage(`{}`)
		if isPlanner {
			switch plannerCalls.Add(1) {
			case 1:
				name = "delegate_role"
				arguments = rolePipelineJSON(t, map[string]any{"plan_version": 1, "step_id": stepID})
			case 2:
				name = "get_step_result"
				arguments = rolePipelineJSON(t, map[string]string{"step_id": stepID})
				if childCalls.Load() != 7 || !strings.Contains(string(raw), childSummary) {
					t.Error("Planner did not receive verified child observation")
				}
			case 3:
				name = "finish"
				arguments = rolePipelineJSON(t, map[string]string{"answer": "Selected immutable HTTP run verified."})
				if !strings.Contains(string(raw), childSummary) {
					t.Error("Planner did not receive retained step result")
				}
			default:
				t.Error("unexpected Planner polling/retry")
				w.WriteHeader(500)
				return
			}
		} else {
			switch childCall := childCalls.Add(1); childCall {
			case 2:
				name = "validate_campaign_draft"
				arguments = rolePipelineJSON(t, autopilot.FuzzerDraftRequest{OperationRefs: []string{selectedOperation}, MaxTests: maxTests, Workers: 1, RPS: 5, DurationSeconds: 10, MutationCategories: []string{"params"}})
			case 3:
				name = "create_campaign"
			case 4:
				name = "start_campaign"
			case 5:
				name = "wait_campaign_run"
			case 6:
				name = "list_findings"
				arguments = json.RawMessage(`{"offset":0,"limit":16}`)
			case 7:
				name = "finish"
				view, err := service.Get(r.Context(), taskID)
				if err != nil {
					t.Error(err)
					w.WriteHeader(500)
					return
				}
				state := view.Document.FuzzerSteps[stepID]
				result := contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: childSummary, Data: rolePipelineJSON(t, roles.FuzzerData{OperationRefs: []string{state.CreateOperationID, state.StartOperationID}, CampaignRefs: []string{state.CampaignID}, RunRefs: []string{state.RunID}, StatisticsRefs: []string{state.RunID}, FindingRefs: []string{}, CompletionCondition: condition, PendingObservation: early}), Limitations: []string{}, Questions: []string{}}
				var wireData map[string]json.RawMessage
				if err := json.Unmarshal(result.Data, &wireData); err != nil {
					t.Error(err)
				}
				wireData["background_operation_refs"] = wireData["operation_refs"]
				delete(wireData, "operation_refs")
				result.Data, _ = json.Marshal(wireData)

				arguments = rolePipelineJSON(t, result)
			default:
				if childCall > 7 {
					t.Error("unexpected model polling/retry", childCall)
					w.WriteHeader(500)
					return
				}
			}
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"model": "fixture-model", "choices": []any{map[string]any{"finish_reason": "tool_calls", "message": map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": fmt.Sprintf("fuzzer-%d", call), "type": "function", "function": map[string]any{"name": name, "arguments": string(arguments)}}}}}}, "usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 30}}); err != nil {
			t.Error(err)
		}
	}))
	defer modelServer.Close()
	registry, err := llm.NewRegistry(config.LLMConfig{}, []config.LLMBackendConfig{{ID: "fixture", Config: config.LLMConfig{Enabled: true, Model: "fixture-model", BaseURL: modelServer.URL + "/v1", MaxTokens: 2048, Timeout: 5 * time.Second}}}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	ports, err := autopilotRolePorts(service, ops, campaigns)
	if err != nil {
		t.Fatal(err)
	}
	factory, err := autopilotRoles(service, registry, ports, autopilot.RoleFactoryOptions{ContextTokens: 32768})
	if err != nil {
		t.Fatal(err)
	}
	planner, err := autopilotPlanner(service, registry, autopilot.PlannerOptions{ContextTokens: 32768}, ports)
	if err != nil {
		t.Fatal(err)
	}
	request := autopilot.PlannerRequest{TaskID: taskID, Key: "run-selected-fuzzer"}
	result, err := planner.Run(ctx, request)
	if err != nil || result.Status != "completed" || result.Reply != "Selected immutable HTTP run verified." || result.Failure != nil {
		view, _ := service.Get(context.Background(), taskID)
		t.Fatal("real Fuzzer failed", result, err, view)
	}
	view, err := service.Get(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	state := view.Document.FuzzerSteps[stepID]
	campaignID = state.CampaignID
	if early {
		select {
		case <-requestEntered:
		case <-ctx.Done():
			t.Fatal("accepted HTTP run never entered target", ctx.Err())
		}
		if !state.ObservationPending || !state.ObservedStarted || view.Document.Task.State != contract.Running || view.Document.Task.Usage.ModelCalls != 10 || modelCalls.Load() != 10 {
			t.Fatal("early finish lost the owned observation obligation", state, view.Document.Task)
		}
		active := false
		for _, resource := range view.Document.Resources {
			active = active || resource.Kind == "run" && (resource.Status == "active" || resource.Status == "reserved")
		}
		if !active {
			t.Fatal("child finish prematurely settled actual run", view.Document.Resources)
		}
		budget, err := db.NewAutopilotStore(database.DB).GetBudget(ctx, taskID)
		if err != nil || budget.Outstanding < 1 || budget.Usage.TargetAttempts != 1 {
			t.Fatal("open response body lost HTTP permit", budget, err)
		}
		stop, err := service.Stop(ctx, command("stop-accepted-run"))
		if err != nil || !stop.Accepted {
			t.Fatal("task Stop rejected", stop, err)
		}
		select {
		case <-requestCanceled:
		case <-ctx.Done():
			t.Fatal("task Stop did not cancel open HTTP response body", ctx.Err())
		}
		deadline := time.NewTimer(8 * time.Second)
		defer deadline.Stop()
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			current, readErr := service.Get(ctx, taskID)
			run, runErr := campaigns.GetRun(ctx, campaignID, state.RunID)
			budget, budgetErr := db.NewAutopilotStore(database.DB).GetBudget(ctx, taskID)
			settled := readErr == nil && !current.Document.FuzzerSteps[stepID].ObservationPending
			if readErr == nil {
				for _, resource := range current.Document.Resources {
					settled = settled && (resource.Status == "terminal" || resource.Status == "unknown")
				}
			}
			if runErr == nil && run != nil && run.Status.Terminal() && settled && budgetErr == nil && budget.Outstanding == 0 {
				if run.Status != model.CampaignStopped {
					t.Fatal("cancelled active HTTP was reported as a successful run", run)
				}
				if !current.StopRequested || current.Document.Task.State == contract.Completed || modelCalls.Load() != 10 {
					t.Fatal("late result undid Stop or called model", current.Document.Task)
				}
				for _, delegation := range current.Document.Delegations {
					var data roles.FuzzerData
					if delegation.Result == nil || json.Unmarshal(delegation.Result.Data, &data) != nil || !data.PendingObservation || delegation.Status != "completed" {
						t.Fatal("Stop rewrote accepted early child result", delegation)
					}
				}
				mu.Lock()
				sent := len(requests)
				mu.Unlock()
				if sent != 1 || budget.Usage.TargetAttempts != 1 || len(current.Document.Delegations) != 1 {
					t.Fatal("Stop resubmitted or lost actual send accounting", sent, budget)
				}
				runs, err := campaigns.ListRuns(ctx, campaignID, 50, 0)
				if err != nil || len(runs) != 1 || runs[0].ID != state.RunID {
					t.Fatal("Stop resubmitted exact run", runs, err)
				}
				return
			}
			select {
			case <-ticker.C:
			case <-deadline.C:
				t.Fatal("detached observation did not drain after Stop", current, run, readErr, runErr, budget, budgetErr)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
		}
	}
	run, err := campaigns.GetRun(ctx, campaignID, state.RunID)
	if err != nil || run == nil || run.ID != state.RunID || run.Status != model.CampaignFinished || run.TestsDone != 2 || run.AlgorithmVersion != model.FrozenCampaignRunAlgorithmVersion || state.ObservationPending {
		t.Fatal("exact run completion missing", run, state, err)
	}
	// Generated fuzz cases may be rejected before sending. The sealed corpus
	// digest proves the exact input version independently of that random outcome.
	private, err := service.GetSnapshot(ctx, taskID, manifest.ExecutionRef)
	if err != nil {
		t.Fatal(err)
	}
	captured, err := contract.ParseExecutionInput(private.Content)
	if err != nil || len(captured.Recordings) != 1 {
		t.Fatal(captured, err)
	}
	var original model.RecordingSession
	if err := json.Unmarshal(captured.Recordings[0].Session, &original); err != nil {
		t.Fatal(err)
	}
	if kind == model.RecordingScenario {
		original.Entries = original.Entries[:2]
	} else {
		original.Entries = []model.Exchange{original.Entries[1]}
	}
	original.EntryCount = len(original.Entries)
	expectedSource := corpus.MemorySource{Sessions: []model.RecordingSession{original}}
	if run.CorpusSHA256 != expectedSource.Digest() {
		t.Fatal("run did not seal original selected version", run.CorpusSHA256, expectedSource.Digest())
	}
	if view.Document.Task.State != contract.Running || view.Document.Task.Usage.ModelCalls != 10 || modelCalls.Load() != 10 || plannerCalls.Load() != 3 || childCalls.Load() != 7 {
		t.Fatal("role finish completed task or model polling escaped accounting", view.Document.Task, modelCalls.Load())
	}
	mu.Lock()
	sent := append([]observedRequest(nil), requests...)
	mu.Unlock()
	maxSends := 2
	if kind == model.RecordingScenario {
		maxSends = 4
	}
	if len(sent) > maxSends || view.Document.Task.Usage.TargetAttempts != int64(len(sent)) || run.Execution.RequestsSent != int64(len(sent)) {
		t.Fatal("setup/target sends escaped task budget", sent, view.Document.Task.Usage)
	}
	setupSeen := false
	for i, request := range sent {
		isSetup := request.path == "/setup/RAW_SOURCE_PATH"
		if request.path != "/target/RAW_SOURCE_PATH" && (!isSetup || kind != model.RecordingScenario) || request.header != "CAPTURED_PRIVATE_HEADER" || request.body != `{"private":"CAPTURED_PRIVATE_BODY"}` {
			t.Fatal("wrong source bytes or unselected request sent", i, request)
		}
		if isSetup && request.query != "baseline=CAPTURED_PRIVATE_QUERY" {
			t.Fatal("setup exchange was mutated", request)
		}
		if kind == model.RecordingScenario {
			if !isSetup && !setupSeen {
				t.Fatal("target sent before its original setup", sent)
			}
			setupSeen = isSetup
		}
	}
	again, err := planner.Run(ctx, request)
	if err != nil || again.TurnID != result.TurnID || again.Status != "completed" || modelCalls.Load() != 10 {
		t.Fatal("repeat Planner interaction executed again", again, err, modelCalls.Load())
	}
	delegation, err := factory.DelegateRole(ctx, autopilot.DelegateRoleRequest{TaskID: taskID, PlanVersion: 1, StepID: stepID})
	if err != nil || delegation.Status != "completed" || len(view.Document.Delegations) != 1 || modelCalls.Load() != 10 {
		t.Fatal("repeat delegation executed again", delegation, err, modelCalls.Load())
	}
	mu.Lock()
	after := len(requests)
	mu.Unlock()
	if after != len(sent) {
		t.Fatal("repeat delegation sent HTTP", after)
	}
	for _, resource := range view.Document.Resources {
		if resource.Status != "terminal" {
			t.Fatal("finished run retained active resource", resource)
		}
	}
	runs, err := campaigns.ListRuns(ctx, campaignID, 50, 0)
	if err != nil || len(runs) != 1 || runs[0].ID != state.RunID {
		t.Fatal("repeat interaction created another run", runs, err)
	}
}
