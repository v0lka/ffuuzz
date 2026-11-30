package cli

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"github.com/v0lka/sp4rk/tools"
)

type fuzzerDraftFindingReader struct{}

func (fuzzerDraftFindingReader) RunFindingRefs(context.Context, string, string, int, int) ([]string, error) {
	return []string{}, nil
}

func fuzzerDraftFixture(t *testing.T) (*autopilot.TaskService, *executionImportStore, *executionImportReader, autopilot.RoleBinding, map[string]tools.Tool) {
	t.Helper()
	service, store, reader, binding, _ := selectedFuzzerFixture(t)
	ctx := context.Background()
	approved := uuid.NewString()
	if err := service.PutSnapshot(ctx, contract.Snapshot{ID: approved, TaskID: binding.TaskID, Kind: "constraints", Content: fuzzerCredentialScope(t).CanonicalJSON(), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	binding.StepID, binding.DelegationID, binding.PlanVersion = uuid.NewString(), uuid.NewString(), 1
	binding.Input.SchemaVersion, binding.Input.StepID, binding.Input.RoleID, binding.Input.PlanVersion = 1, binding.StepID, "fuzzer", 1
	binding.Input.Objective, binding.Input.ConstraintsRef = "Check selected immutable operation", approved
	binding.Input.Input.CompletionCondition = "run_terminal"
	store.view.Document.Task.Epoch = service.Epoch()
	store.view.Document.Task.State, store.view.Document.Task.Revision, store.view.Document.Task.PlanVersion = contract.Running, 1, 1
	store.view.Document.Task.Limits = contract.DefaultLimits()
	store.view.Document.Task.StartedAt, store.view.Document.Task.DeadlineAt = time.Now(), time.Now().Add(time.Hour)
	store.view.Document.Task.ApprovedConstraintsRef, store.view.Document.Task.ConstraintsRef = approved, approved
	store.view.Document.Steps = map[string]contract.Step{binding.StepID: {ID: binding.StepID, Role: "fuzzer", Objective: binding.Input.Objective, Status: "running"}}
	inputRaw, _ := json.Marshal(binding.Input)
	store.view.Document.Delegations = map[string]contract.Delegation{binding.DelegationID: {ID: binding.DelegationID, StepID: binding.StepID, PlanVersion: 1, Epoch: service.Epoch(), Status: "running", Execution: &contract.DelegationExecution{RoleID: "fuzzer", Input: inputRaw}}}
	store.view.Document.Plans = []contract.Plan{{Version: 1, ConstraintsRef: approved, Steps: []contract.Step{store.view.Document.Steps[binding.StepID]}}}
	store.view.Document.Receipts = map[string]contract.Receipt{}
	ops := operations.NewEphemeral(operations.Config{})
	t.Cleanup(func() { _ = ops.Close(context.Background()) })
	ports, err := autopilotFuzzerPorts(service, ops, fuzzerDraftFindingReader{})
	if err != nil {
		t.Fatal(err)
	}
	bound, err := ports.Tools(ctx, binding)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]tools.Tool{}
	for _, tool := range bound {
		byName[tool.Name()] = tool
	}
	return service, store, reader, binding, byName
}

func freezeFuzzerDraft(t *testing.T, binding autopilot.RoleBinding, bound map[string]tools.Tool) {
	t.Helper()
	catalog, err := bound["get_mutation_catalog"].Execute(context.Background(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Input autopilot.FuzzerInputInfo `json:"input"`
	}
	if json.Unmarshal([]byte(catalog.Content), &payload) != nil || len(payload.Input.OperationRefs) != 1 {
		t.Fatal("missing selected operation", catalog.Content)
	}
	req := autopilot.FuzzerDraftRequest{OperationRefs: payload.Input.OperationRefs, MaxTests: 1, Workers: 1, RPS: 1, DurationSeconds: 30, MutationCategories: []string{"path_query", "headers", "json_body", "params"}}
	raw, _ := json.Marshal(req)
	validated, err := bound["validate_campaign_draft"].Execute(context.Background(), raw)
	if err != nil || strings.Contains(validated.Content, "PRIVATE") || strings.Contains(validated.Content, "fixture-credential") {
		t.Fatal("draft validation leaked private config or failed", validated.Content, err, binding.StepID)
	}
}

func TestFuzzerCatalogAndDraftKeepPrivateTrafficOutOfModelAndProtectExecutionFlags(t *testing.T) {
	service, store, reader, binding, bound := fuzzerDraftFixture(t)
	catalog, err := bound["get_mutation_catalog"].Execute(context.Background(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"PRIVATE", "AP8=", "secret=", "/users/", "Authorization"} {
		if strings.Contains(catalog.Content, secret) {
			t.Fatal("model catalog leaked captured source", secret, catalog.Content)
		}
	}
	var payload struct {
		Input      autopilot.FuzzerInputInfo `json:"input"`
		Categories []string                  `json:"mutation_categories"`
	}
	if json.Unmarshal([]byte(catalog.Content), &payload) != nil || !reflect.DeepEqual(payload.Categories, []string{"path_query", "headers", "json_body", "params"}) || len(payload.Input.MutationCatalog) != 4 {
		t.Fatal("model received an uncontrolled mutation catalog", catalog.Content)
	}
	freezeFuzzerDraft(t, binding, bound)
	state := store.view.Document.FuzzerSteps[binding.StepID]
	draft, err := decodeFuzzerDraft(state.Draft)
	if err != nil {
		t.Fatal(err)
	}
	cfg := draft.Config
	if cfg.Target.BaseURL != (model.TargetInfo{Scheme: "http", Host: "fixture.test", Port: 80}).Origin() || cfg.Limits.SequenceShare != 0 || cfg.Mutations.Sequence || cfg.Mutations.DependencyInference || cfg.Mutations.StateMachine || cfg.Mutations.LLM.Enabled || cfg.ML.Enabled() || cfg.LLMBackend != "" || cfg.Mutations.AllowMalformedHeaders || cfg.Mutations.AllowMalformedURI || len(cfg.ExtractionRules) != 0 || !cfg.Mutations.PathQuery || !cfg.Mutations.Headers || !cfg.Mutations.JSONBody || !cfg.Mutations.Params {
		t.Fatal("draft enabled work outside selected HTTP profile", cfg)
	}
	frozen := autopilot.FuzzerFrozenDraft{Content: state.Draft, OperationRefs: state.OperationRefs, CredentialRefs: state.CredentialRefs}
	_, input, err := checkedFuzzerDraft(context.Background(), service, binding, frozen)
	if err != nil || input.Read == nil {
		t.Fatal("frozen inputs could not be rechecked", err)
	}
	reader.recordings = nil
	reader.value = contract.ReconMetadata{}
	var read []model.RecordingSession
	if err := input.Read(context.Background(), func(session model.RecordingSession) error { read = append(read, session); return nil }); err != nil || len(read) != 1 || read[0].Entries[0].Request.Headers["Authorization"][0] != "PRIVATE_AUTH" || reader.executionCalls != 1 || reader.calls != 0 {
		t.Fatal("execution lost captured headers or reloaded mutable source", read, err)
	}
	private := store.snapshots[input.SnapshotID]
	private.ExpiresAt = time.Now().Add(-time.Second)
	store.snapshots[input.SnapshotID] = private
	if err := input.Read(context.Background(), func(model.RecordingSession) error { t.Error("expired source reached engine"); return nil }); err == nil || reader.executionCalls != 1 {
		t.Fatal("expired input fell back to mutable recording", err, reader.executionCalls)
	}
}

func TestFuzzerReplanCanNarrowPolicyAgainstOriginalFrozenInput(t *testing.T) {
	service, store, _, binding, bound := fuzzerDraftFixture(t)
	freezeFuzzerDraft(t, binding, bound)
	state := store.view.Document.FuzzerSteps[binding.StepID]
	frozen := autopilot.FuzzerFrozenDraft{Content: state.Draft, OperationRefs: state.OperationRefs, CredentialRefs: state.CredentialRefs}
	for _, excluded := range []bool{false, true} {
		raw := string(fuzzerCredentialScope(t).CanonicalJSON())
		raw = strings.Replace(raw, `"allow_paths":["/users"]`, `"allow_paths":["/users/PRIVATE_PATH"]`, 1)
		if excluded {
			raw = strings.Replace(raw, `"exclude_paths":[]`, `"exclude_paths":["/users/PRIVATE_PATH"]`, 1)
		}
		scope, err := policy.Parse([]byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		ref := uuid.NewString()
		if err := service.PutSnapshot(context.Background(), contract.Snapshot{ID: ref, TaskID: binding.TaskID, Kind: "constraints", Content: scope.CanonicalJSON(), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
			t.Fatal(err)
		}
		store.view.Document.Task.ApprovedConstraintsRef = ref
		binding.Input.ConstraintsRef = ref
		_, _, err = checkedFuzzerDraft(context.Background(), service, binding, frozen)
		if !excluded && err != nil || excluded && !errors.Is(err, contract.ErrPermission) {
			t.Fatal("narrowing did not recheck retained private target bytes", excluded, err)
		}
	}
}

func TestFuzzerDraftToolRejectsModelSuppliedTargetBackendAndProtectedConfig(t *testing.T) {
	for _, field := range []string{"target_base_url", "recording_ids", "config", "mutations", "llm_backend"} {
		t.Run(field, func(t *testing.T) {
			_, store, _, binding, bound := fuzzerDraftFixture(t)
			catalog, err := bound["get_mutation_catalog"].Execute(context.Background(), json.RawMessage(`{}`))
			if err != nil {
				t.Fatal(err)
			}
			var facts struct {
				Input autopilot.FuzzerInputInfo `json:"input"`
			}
			if json.Unmarshal([]byte(catalog.Content), &facts) != nil || len(facts.Input.OperationRefs) == 0 {
				t.Fatal(catalog.Content)
			}
			request := map[string]any{"operation_refs": facts.Input.OperationRefs, "max_tests": 1, "workers": 1, "rps": 1, "duration_seconds": 1, "mutation_categories": []string{"headers"}, field: "MODEL_CONTROLLED_VALUE"}
			raw, _ := json.Marshal(request)
			if _, err := bound["validate_campaign_draft"].Execute(context.Background(), raw); !errors.Is(err, contract.ErrInvalid) || len(store.view.Document.FuzzerSteps[binding.StepID].Draft) != 0 {
				t.Fatal("model override entered retained draft", field, err)
			}
		})
	}
}
