package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"github.com/v0lka/sp4rk/tools"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/config"
	"ffuuzz/internal/llm"
)

// The fixture implements the same clone/CAS and independent budget boundaries
// consumed by TaskService; unsupported storage methods are deliberately absent.
type rolePipelineStore struct {
	contract.Store
	mu           sync.Mutex
	view         contract.View
	snapshots    map[string]contract.Snapshot
	budget       contract.BudgetView
	permits      map[string]contract.BudgetPermit
	reservations []contract.BudgetRequest
	settlements  []contract.BudgetSettlement
}

func cloneRolePipelineDocument(doc contract.Document) (contract.Document, error) {
	raw, err := json.Marshal(doc)
	if err != nil {
		return contract.Document{}, err
	}
	var copied contract.Document
	err = json.Unmarshal(raw, &copied)
	return copied, err
}

func (s *rolePipelineStore) Get(ctx context.Context, taskID string) (*contract.View, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if taskID != s.view.Document.Task.ID {
		return nil, contract.ErrNotFound
	}
	doc, err := cloneRolePipelineDocument(s.view.Document)
	if err != nil {
		return nil, err
	}
	doc.Task.Usage.ModelCalls = s.budget.Usage.ModelCalls
	doc.Task.Usage.InputTokens = s.budget.Usage.InputTokens
	doc.Task.Usage.OutputTokens = s.budget.Usage.OutputTokens
	return &contract.View{Document: doc, StopRequested: s.view.StopRequested}, nil
}

func (s *rolePipelineStore) Save(ctx context.Context, write contract.Write) (contract.Receipt, error) {
	if err := ctx.Err(); err != nil {
		return contract.Receipt{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	current := &s.view.Document
	if old, ok := current.Receipts[write.Receipt.KeyHash]; ok {
		if old.Fingerprint != write.Receipt.Fingerprint || old.Kind != write.Receipt.Kind {
			return contract.Receipt{}, contract.ErrConflict
		}
		return old, nil
	}
	if write.Create || write.Document.Task.ID != current.Task.ID || write.Document.Task.Epoch != current.Task.Epoch ||
		write.ExpectedRevision != current.Task.Revision || write.Document.Task.Revision != current.Task.Revision+1 ||
		write.Document.Receipts[write.Receipt.KeyHash] != write.Receipt {
		return contract.Receipt{}, contract.ErrConflict
	}
	if s.view.StopRequested && !write.AllowStopped {
		return contract.Receipt{}, contract.ErrStopped
	}
	doc, err := cloneRolePipelineDocument(write.Document)
	if err != nil {
		return contract.Receipt{}, err
	}
	s.view.Document = doc
	return write.Receipt, nil
}

func (s *rolePipelineStore) GetSnapshot(ctx context.Context, taskID, snapshotID string) (*contract.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	snapshot, ok := s.snapshots[snapshotID]
	if !ok || snapshot.TaskID != taskID {
		return nil, contract.ErrNotFound
	}
	snapshot.Content = bytes.Clone(snapshot.Content)
	return &snapshot, nil
}

func (s *rolePipelineStore) GetBudget(ctx context.Context, taskID string) (contract.BudgetView, error) {
	if err := ctx.Err(); err != nil {
		return contract.BudgetView{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if taskID != s.view.Document.Task.ID {
		return contract.BudgetView{}, contract.ErrNotFound
	}
	return s.budget, nil
}

func (s *rolePipelineStore) ReserveBudget(ctx context.Context, req contract.BudgetRequest) (contract.BudgetPermit, error) {
	if err := ctx.Err(); err != nil {
		return contract.BudgetPermit{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	task := s.view.Document.Task
	if req.TaskID != task.ID || req.Epoch != task.Epoch || req.TaskRevision != task.Revision || req.PolicyRef != task.ApprovedConstraintsRef || req.BackendID != task.BackendID || req.Kind != "model" || req.InputTokens <= 0 || req.OutputTokens <= 0 {
		return contract.BudgetPermit{}, contract.ErrConflict
	}
	if old, exists := s.permits[req.ID]; exists {
		old.Fresh = false
		return old, nil
	}
	if s.view.StopRequested || task.State != contract.Running || !task.DeadlineAt.After(time.Now()) {
		return contract.BudgetPermit{}, contract.ErrStopped
	}
	if s.budget.Usage.ModelCalls >= task.Limits.ModelCalls || s.budget.Usage.InputTokens+s.budget.Usage.OutputTokens+req.InputTokens+req.OutputTokens > task.Limits.Tokens {
		return contract.BudgetPermit{}, contract.ErrBudget
	}
	permit := contract.BudgetPermit{ID: req.ID, TaskID: req.TaskID, Epoch: req.Epoch, Kind: req.Kind, InputTokens: req.InputTokens, OutputTokens: req.OutputTokens, Status: "reserved", Fresh: true}
	s.permits[req.ID] = permit
	s.reservations = append(s.reservations, req)
	s.budget.Outstanding++
	s.budget.Usage.ModelCalls++
	s.budget.Usage.InputTokens += req.InputTokens
	s.budget.Usage.OutputTokens += req.OutputTokens
	return permit, nil
}

func (s *rolePipelineStore) SettleBudget(ctx context.Context, req contract.BudgetSettlement) (contract.BudgetPermit, error) {
	if err := ctx.Err(); err != nil {
		return contract.BudgetPermit{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	permit, ok := s.permits[req.ID]
	if !ok || permit.TaskID != req.TaskID || permit.Epoch != req.Epoch || req.InputTokens < 0 || req.OutputTokens < 0 {
		return contract.BudgetPermit{}, contract.ErrConflict
	}
	if permit.Status != "reserved" {
		if permit.Attempted != req.Attempted || permit.InputTokens != req.InputTokens || permit.OutputTokens != req.OutputTokens || permit.Estimated != req.Estimated {
			return contract.BudgetPermit{}, contract.ErrConflict
		}
		return permit, nil
	}
	s.budget.Usage.InputTokens += req.InputTokens - permit.InputTokens
	s.budget.Usage.OutputTokens += req.OutputTokens - permit.OutputTokens
	if !req.Attempted {
		s.budget.Usage.ModelCalls--
	}
	s.budget.Outstanding--
	s.budget.Estimated = s.budget.Estimated || req.Estimated
	permit.Status, permit.Fresh = "settled", false
	permit.Attempted, permit.Estimated = req.Attempted, req.Estimated
	permit.InputTokens, permit.OutputTokens = req.InputTokens, req.OutputTokens
	s.permits[req.ID] = permit
	s.settlements = append(s.settlements, req)
	return permit, nil
}

type rolePipelineTool struct {
	tools.BaseTool
	calls *atomic.Int32
}

func (r *rolePipelineTool) Execute(ctx context.Context, input json.RawMessage) (tools.ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return tools.ToolResult{}, err
	}
	var args struct {
		Page int `json:"page"`
	}
	if err := json.Unmarshal(input, &args); err != nil || args.Page != 0 {
		return tools.ToolResult{}, contract.ErrInvalid
	}
	r.calls.Add(1)
	return tools.ToolResult{Content: `{"facts":["selected fixture evidence"]}`}, nil
}

func rolePipelineJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestAutopilotRolesSavedBackendSDKCommitAndBudget(t *testing.T) {
	for _, mode := range []string{"implicit_text_rejected", "tool_then_explicit_finish"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			taskID, stepID, inputID, constraintsID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
			now := time.Now().UTC()
			input := roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: inputID}}}
			step := contract.Step{ID: stepID, Role: "recon", Objective: "Inspect selected fixture inputs", Input: rolePipelineJSON(t, input), DependsOn: []string{}, Required: true, Status: "pending"}
			task := contract.Task{ID: taskID, Goal: "Inspect a selected recording", BackendID: "saved", State: contract.Running, Revision: 1, PlanVersion: 1, ConstraintsRef: constraintsID, ApprovedConstraintsRef: constraintsID, Limits: contract.DefaultLimits(), CreatedAt: now, UpdatedAt: now, StartedAt: now, DeadlineAt: now.Add(time.Minute)}
			store := &rolePipelineStore{view: contract.View{Document: contract.Document{Task: task, Plans: []contract.Plan{{Version: 1, ConstraintsRef: constraintsID, Steps: []contract.Step{step}}}, Steps: map[string]contract.Step{stepID: step}, Delegations: map[string]contract.Delegation{}, Actions: map[string]contract.Action{}, Resources: map[string]contract.Resource{}, Receipts: map[string]contract.Receipt{}}}, snapshots: map[string]contract.Snapshot{}, permits: map[string]contract.BudgetPermit{}}
			for id, content := range map[string][]byte{inputID: []byte(`{"selected":"redacted fixture"}`), constraintsID: []byte(`{"schema_version":1,"targets":[{"origin":"http://fixture.test","allow_paths":["/"],"exclude_paths":[],"methods":["GET"]}],"credentials":[],"tools":{"recon":["inspect_inputs"]},"redirects":"none"}`)} {
				kind := "input"
				if id == constraintsID {
					kind = "constraints"
				}
				digest := sha256.Sum256(content)
				store.snapshots[id] = contract.Snapshot{ID: id, TaskID: taskID, Kind: kind, SHA256: hex.EncodeToString(digest[:]), Content: content, ExpiresAt: now.Add(time.Hour), Available: true}
			}
			service, err := autopilot.New(store, func(context.Context) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer closeCancel()
				if err := service.Close(closeCtx); err != nil {
					t.Error(err)
				}
			}()
			store.view.Document.Task.Epoch = service.Epoch()
			result := contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Selected fixture inspected", Data: rolePipelineJSON(t, roles.ReconData{OperationRefs: []string{}, ExchangeRefs: []string{}, SetupDependencies: []roles.SetupDependency{}, Coverage: roles.Coverage{UsableOperationRefs: []string{}, MissingInputs: []string{}}}), Limitations: []string{}, Questions: []string{}}
			finishArguments := string(rolePipelineJSON(t, result))
			var httpCalls, toolCalls, deniedCalls, validations, cleanups, overriddenModel atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var request struct {
					Model             string `json:"model"`
					MaxTokens         int    `json:"max_tokens"`
					Stream            bool   `json:"stream"`
					ParallelToolCalls bool   `json:"parallel_tool_calls"`
					Tools             []struct {
						Function struct{ Name string } `json:"function"`
					} `json:"tools"`
					Messages []struct {
						Role, Content string
						ToolCallID    string `json:"tool_call_id"`
					} `json:"messages"`
				}
				if json.NewDecoder(r.Body).Decode(&request) != nil {
					t.Error("invalid model request")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				call := httpCalls.Add(1)
				store.mu.Lock()
				if store.budget.Outstanding != 1 || len(store.reservations) != int(call) || len(store.settlements) != int(call)-1 {
					t.Error("model transport entered before durable admission", store.budget)
				}
				store.mu.Unlock()
				if r.URL.Path != "/v1/chat/completions" || request.Model != "pipeline-saved-model" || request.MaxTokens != 256 || request.Stream || request.ParallelToolCalls || len(request.Tools) != 2 || request.Tools[0].Function.Name != "inspect_inputs" || request.Tools[1].Function.Name != "finish" {
					t.Error("saved backend or exact native tools escaped", request)
				}
				if call == 1 && (len(request.Messages) != 2 || request.Messages[0].Role != "system" || request.Messages[1].Role != "user") {
					t.Error("executor inherited unexpected history")
				}
				message := map[string]any{"role": "assistant", "content": "ready without explicit finish"}
				stopReason := "stop"
				if mode == "tool_then_explicit_finish" {
					name, arguments, callID := "inspect_inputs", `{"page":0}`, "inspect-1"
					if call == 2 {
						name, arguments, callID = "finish", finishArguments, "finish-1"
						found := false
						for _, m := range request.Messages {
							found = found || m.Role == "tool" && m.ToolCallID == "inspect-1" && strings.Contains(m.Content, "selected fixture evidence")
						}
						if !found {
							t.Error("native tool observation was not passed to the model")
						}
					}
					message["content"] = ""
					message["tool_calls"] = []any{map[string]any{"id": callID, "type": "function", "function": map[string]any{"name": name, "arguments": arguments}}}
					stopReason = "tool_calls"
				}
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(map[string]any{"model": "pipeline-saved-model", "choices": []any{map[string]any{"finish_reason": stopReason, "message": message}}, "usage": map[string]any{"prompt_tokens": 35, "completion_tokens": 12}}); err != nil {
					t.Error(err)
				}
			}))
			defer server.Close()
			registry, err := llm.NewRegistry(config.LLMConfig{}, []config.LLMBackendConfig{{ID: "saved", Config: config.LLMConfig{Enabled: true, Model: "pipeline-saved-model", APIKey: "fixture-key", BaseURL: server.URL + "/v1", MaxTokens: 256, Timeout: 2 * time.Second}}}, zerolog.Nop())
			if err != nil {
				t.Fatal(err)
			}
			newTool := func(name string, count *atomic.Int32) *rolePipelineTool {
				return &rolePipelineTool{BaseTool: tools.BaseTool{ToolName: name, ToolDescription: "Inspect selected task inputs", ToolGroup: tools.GroupRemoteRead, Policy: tools.PolicyAlwaysAllow, Schema: json.RawMessage(`{"type":"object","properties":{"page":{"type":"integer","minimum":0}},"required":["page"],"additionalProperties":false}`)}, calls: count}
			}
			ports := autopilot.RolePorts{
				Model: func(context.Context, string, int) (autopilot.RoleModel, error) {
					overriddenModel.Add(1)
					return autopilot.RoleModel{}, errors.New("caller-provided model override must not run")
				},
				Prepare: func(_ context.Context, p autopilot.RolePreparation) (roles.RoleInput, error) {
					if p.Task.ID != taskID || p.Step.ID != stepID || p.Plan.Version != 1 {
						return roles.RoleInput{}, contract.ErrPermission
					}
					return input, nil
				},
				Tools: func(_ context.Context, b autopilot.RoleBinding) ([]tools.Tool, error) {
					if b.TaskID != taskID || b.StepID != stepID || b.RoleID != "recon" || b.DelegationID == "" {
						return nil, contract.ErrPermission
					}
					return []tools.Tool{newTool("inspect_inputs", &toolCalls), newTool("get_endpoint_tree", &deniedCalls)}, nil
				},
				ValidateResult: func(_ context.Context, b autopilot.RoleBinding, candidate *contract.RoleResult) error {
					validations.Add(1)
					if b.TaskID != taskID || b.StepID != stepID || b.RoleID != "recon" || len(b.Input.Input.Sources) != 1 || b.Input.Input.Sources[0].ID != inputID || candidate.Outcome != "ready" || candidate.Summary != result.Summary {
						return contract.ErrRoleResult
					}
					return nil
				},
				Cleanup: func(context.Context, autopilot.RoleBinding) error { cleanups.Add(1); return nil },
			}
			factory, err := autopilotRoles(service, registry, ports, autopilot.RoleFactoryOptions{ContextTokens: 16384})
			if err != nil {
				t.Fatal(err)
			}
			request := autopilot.DelegateRoleRequest{TaskID: taskID, PlanVersion: 1, StepID: stepID}
			observed, err := factory.DelegateRole(ctx, request)
			if err != nil {
				t.Fatal(err)
			}
			expectedCalls := int32(1)
			if mode == "tool_then_explicit_finish" {
				expectedCalls = 2
				if observed.Status != "completed" || observed.ResultRef == nil || observed.Error != nil || toolCalls.Load() != 1 || validations.Load() != 2 || cleanups.Load() != 0 {
					t.Fatal("verified SDK result was not committed", observed, toolCalls.Load(), validations.Load(), cleanups.Load())
				}
			} else if observed.Status != "failed" || observed.ResultRef != nil || observed.Error == nil || toolCalls.Load() != 0 || validations.Load() != 0 || cleanups.Load() != 1 {
				t.Fatal("implicit text was accepted as a role result", observed, toolCalls.Load(), validations.Load(), cleanups.Load())
			}
			if overriddenModel.Load() != 0 || deniedCalls.Load() != 0 || httpCalls.Load() != expectedCalls {
				t.Fatal("backend override, forbidden tool or duplicate inference", overriddenModel.Load(), deniedCalls.Load(), httpCalls.Load())
			}
			view, err := service.Get(ctx, taskID)
			if err != nil {
				t.Fatal(err)
			}
			delegation := view.Document.Delegations[observed.DelegationID]
			provenance := delegation.Execution
			if provenance == nil || provenance.BackendID != "saved" || provenance.ModelIdentity != "openai/pipeline-saved-model" || provenance.RoleID != "recon" || len(provenance.ProfileSHA256) != 64 || len(provenance.InputSHA256) != 64 || view.Document.Task.Usage.ChildLaunches != 1 || view.Document.Task.Usage.ModelCalls != int64(expectedCalls) {
				t.Fatal("saved backend/provenance/usage were not retained", provenance, view.Document.Task.Usage)
			}
			store.mu.Lock()
			if len(store.reservations) != int(expectedCalls) || len(store.settlements) != int(expectedCalls) || store.budget.Outstanding != 0 || store.budget.Usage.InputTokens != int64(expectedCalls)*35 || store.budget.Usage.OutputTokens != int64(expectedCalls)*12 || store.budget.Estimated {
				t.Error("model I/O was not durably reserved and settled", store.budget, store.reservations, store.settlements)
			}
			for i, reservation := range store.reservations {
				if i >= len(store.settlements) {
					continue
				}
				settled := store.settlements[i]
				if reservation.BackendID != "saved" || reservation.OutputTokens != 256 || reservation.InputTokens <= 0 || reservation.Kind != "model" || !settled.Attempted || settled.Estimated || settled.ID != reservation.ID || settled.InputTokens != 35 || settled.OutputTokens != 12 {
					t.Error("saved model admission lost", reservation, settled)
				}
			}
			store.mu.Unlock()
			if duplicate, err := factory.DelegateRole(ctx, request); err != nil || duplicate.DelegationID != observed.DelegationID || duplicate.Status != observed.Status || httpCalls.Load() != expectedCalls {
				t.Fatal("duplicate observation repeated model work", duplicate, err)
			}
		})
	}
}
