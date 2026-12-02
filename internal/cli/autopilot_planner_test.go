package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/config"
	"ffuuzz/internal/llm"
)

func TestAutopilotPlannerConductorReconSavedBackendAndSharedBudget(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	taskID, stepID, inputID, constraintsID, recordingID, exchangeID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	now := time.Now().UTC()
	step := contract.Step{ID: stepID, Role: "recon", Objective: "Inspect selected recording", Input: rolePipelineJSON(t, contract.PlanStepInput{InputSources: []contract.InputBinding{{Kind: "snapshot", ID: inputID}}}), DependsOn: []string{}, Required: true, Status: "pending"}
	task := contract.Task{ID: taskID, Goal: "Inspect selected recording", GoalVersion: 1, InputRefs: []string{inputID}, BackendID: "saved", State: contract.Running, Revision: 1, PlanVersion: 1, ConstraintsRef: constraintsID, ApprovedConstraintsRef: constraintsID, Limits: contract.DefaultLimits(), CreatedAt: now, UpdatedAt: now, StartedAt: now, DeadlineAt: now.Add(time.Minute)}
	store := &rolePipelineStore{view: contract.View{Document: contract.Document{Task: task, Plans: []contract.Plan{{Version: 1, ConstraintsRef: constraintsID, InputVersion: 1, Steps: []contract.Step{step}}}, Steps: map[string]contract.Step{stepID: step}, Delegations: map[string]contract.Delegation{}, Actions: map[string]contract.Action{}, Resources: map[string]contract.Resource{}, Receipts: map[string]contract.Receipt{}}}, snapshots: map[string]contract.Snapshot{}, permits: map[string]contract.BudgetPermit{}}
	scopeJSON := []byte(`{"schema_version":1,"targets":[{"origin":"http://fixture.test","allow_paths":["/"],"exclude_paths":[],"methods":["GET"]}],"credentials":[],"tools":{"planner":["get_task_context","inspect_inputs","ask_user","propose_plan","delegate_role","get_step_result","request_task_stop"],"recon":["inspect_inputs","get_endpoint_tree"]},"redirects":"none"}`)
	scope, err := policy.Parse(scopeJSON)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := testReconManifest(t, taskID, inputID, constraintsID, []string{recordingID}, contract.ReconMetadata{Recordings: []contract.ReconRecording{{ID: recordingID, Kind: "independent", Scheme: "http", Host: "fixture.test", Port: 80, EntryCount: 1}}, Exchanges: []contract.ReconExchange{{ID: exchangeID, RecordingID: recordingID, Sequence: 0, Method: "GET", Path: "/private-token", Status: 200}}}, scope)
	if err != nil {
		t.Fatal(err)
	}
	for id, content := range map[string][]byte{inputID: rolePipelineJSON(t, manifest), constraintsID: scopeJSON} {
		kind := "input"
		if id == constraintsID {
			kind = "constraints"
		}
		sum := sha256.Sum256(content)
		store.snapshots[id] = contract.Snapshot{ID: id, TaskID: taskID, Kind: kind, SHA256: hex.EncodeToString(sum[:]), Content: content, Available: true, ExpiresAt: now.Add(time.Hour)}
	}
	service, err := autopilot.New(store, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := service.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	store.view.Document.Task.Epoch = service.Epoch()
	operationID := manifest.Operations[0].ID
	result := contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Selected inventory inspected", Data: rolePipelineJSON(t, roles.ReconData{OperationRefs: []string{operationID}, ExchangeRefs: []string{exchangeID}, SetupDependencies: []roles.SetupDependency{}, Coverage: roles.Coverage{UsableOperationRefs: []string{operationID}, MissingInputs: []string{}}}), Limitations: []string{}, Questions: []string{}}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request struct {
			Model string `json:"model"`
			Tools []struct {
				Function struct {
					Name       string          `json:"name"`
					Parameters json.RawMessage `json:"parameters"`
				} `json:"function"`
			} `json:"tools"`
			Messages []struct{ Role, Content string } `json:"messages"`
		}
		if json.NewDecoder(r.Body).Decode(&request) != nil {
			t.Error("invalid request")
			w.WriteHeader(400)
			return
		}
		n := calls.Add(1)
		store.mu.Lock()
		if store.budget.Outstanding != 1 || len(store.settlements) != int(n)-1 {
			t.Error("Planner retained inference slot during delegation", store.budget)
		}
		store.mu.Unlock()
		if request.Model != "planner-fixture" {
			t.Error("saved backend lost")
		}
		for _, m := range request.Messages {
			if strings.Contains(m.Content, "/private-token") {
				t.Error("private source path reached model")
			}
		}
		isPlanner := false
		for _, tool := range request.Tools {
			isPlanner = isPlanner || tool.Function.Name == "delegate_role"
		}
		name := "finish"
		var args any = map[string]any{"answer": "Recon inspected the selected recording; the task remains running."}
		switch n {
		case 1:
			if !isPlanner {
				t.Error("expected Planner")
			}
			name, args = "delegate_role", map[string]any{"plan_version": 1, "step_id": stepID}
		case 2:
			if isPlanner {
				t.Error("expected isolated child")
			}
			name = "inspect_inputs"
			for _, tool := range request.Tools {
				if tool.Function.Name != name {
					continue
				}
				var err error
				args, err = autopilotProductReconReadArguments(tool.Function.Parameters, inputID, 8)
				if err != nil {
					t.Error("Recon fixture did not receive a usable bound reader schema", err)
					w.WriteHeader(http.StatusInternalServerError)
					return
				}
			}
		case 3:
			if isPlanner {
				t.Error("expected isolated child")
			}
			args = result
		case 4:
			if !isPlanner {
				t.Error("expected Planner result observation")
			}
			name, args = "get_step_result", map[string]any{"step_id": stepID}
		case 5:
			found := false
			for _, m := range request.Messages {
				found = found || m.Role == "tool" && strings.Contains(m.Content, "Selected inventory inspected")
			}
			if !isPlanner || !found {
				t.Error("Planner did not receive committed result")
			}
		default:
			t.Error("unexpected model replay", n)
		}
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(map[string]any{"model": "planner-fixture", "choices": []any{map[string]any{"finish_reason": "tool_calls", "message": map[string]any{"role": "assistant", "content": "", "tool_calls": []any{map[string]any{"id": uuid.NewString(), "type": "function", "function": map[string]any{"name": name, "arguments": string(rolePipelineJSON(t, args))}}}}}}, "usage": map[string]any{"prompt_tokens": 35, "completion_tokens": 12}}); err != nil {
			t.Error(err)
		}
	}))
	defer server.Close()
	registry, err := llm.NewRegistry(config.LLMConfig{}, []config.LLMBackendConfig{{ID: "saved", Config: config.LLMConfig{Enabled: true, Model: "planner-fixture", APIKey: "fixture-key", BaseURL: server.URL + "/v1", MaxTokens: 1024, Timeout: 2 * time.Second}}}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	planner, err := autopilotPlanner(service, registry, autopilot.PlannerOptions{ContextTokens: 32768})
	if err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 0 {
		t.Fatal("construction invoked model")
	}
	request := autopilot.PlannerRequest{TaskID: taskID, Key: "run"}
	observed, err := planner.Run(ctx, request)
	if err != nil || observed.Status != "completed" {
		t.Fatal(observed, err)
	}
	again, err := planner.Run(ctx, request)
	if err != nil || again.TurnID != observed.TurnID || calls.Load() != 5 {
		t.Fatal("duplicate replayed inference", again, err, calls.Load())
	}
	view, err := service.Get(ctx, taskID)
	if err != nil {
		t.Fatal(err)
	}
	if view.Document.Task.State != contract.Running || view.Document.Task.Usage.ModelCalls != 5 || view.Document.Task.Usage.ChildLaunches != 1 || view.Document.Steps[stepID].Status != "completed" {
		t.Fatal("interaction completed task or lost durable accounting", view.Document.Task)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.budget.Outstanding != 0 || len(store.settlements) != 5 || store.budget.Usage.InputTokens != 175 || store.budget.Usage.OutputTokens != 60 {
		t.Fatal("unsettled model budget", store.budget)
	}
}
