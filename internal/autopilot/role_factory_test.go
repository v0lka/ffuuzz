package autopilot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/tools"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

type factoryCaller func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error)

func (f factoryCaller) Call(ctx context.Context, r spark.ChatRequest) (*spark.ChatResponse, error) {
	return f(ctx, r)
}

func factoryJSON(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func factoryFinish(t *testing.T, result contract.RoleResult) *spark.ChatResponse {
	t.Helper()
	return &spark.ChatResponse{Model: "fixture", StopReason: "tool_use", Message: spark.Message{Role: "assistant", ToolCalls: []spark.ToolCall{{ID: "finish-1", Name: "finish", Input: factoryJSON(t, map[string]string{"answer": string(factoryJSON(t, result))})}}}}
}

func roleFactoryFixture(t *testing.T, role string) (fixture, string, RolePorts, contract.RoleResult, *atomic.Int32) {
	t.Helper()
	f := foundation(t, false, 1)
	f.steps[0].Role = role
	snapshotID := uuid.NewString()
	kind := "input"
	if role == "reporter" {
		kind = "report"
	}
	if err := f.service.PutSnapshot(context.Background(), contract.Snapshot{ID: snapshotID, TaskID: f.id, Kind: kind, Content: []byte(`{"selected":"redacted fixture"}`), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.PutPlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	result := contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Fixture evidence inspected", Limitations: []string{}, Questions: []string{}}
	switch role {
	case "recon":
		result.Data = factoryJSON(t, roles.ReconData{OperationRefs: []string{}, ExchangeRefs: []string{}, SetupDependencies: []roles.SetupDependency{}, Coverage: roles.Coverage{UsableOperationRefs: []string{}, MissingInputs: []string{}}})
	case "fuzzer":
		result.Data = factoryJSON(t, roles.FuzzerData{OperationRefs: []string{uuid.NewString()}, CampaignRefs: []string{uuid.NewString()}, RunRefs: []string{uuid.NewString()}, StatisticsRefs: []string{}, FindingRefs: []string{}, CompletionCondition: "run_terminal"})
	case "triage":
		result.Data = factoryJSON(t, roles.TriageData{FindingRefs: []string{}, EvidenceRefs: []string{}, AttemptRefs: []string{}, Assessments: []roles.Assessment{}})
	case "reporter":
		result.Data = factoryJSON(t, roles.ReporterData{PriorityFindingIDs: []string{}, Recommendations: []roles.Recommendation{}})
	}
	calls := &atomic.Int32{}
	ports := RolePorts{
		Prepare: func(_ context.Context, p RolePreparation) (roles.RoleInput, error) {
			return roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: snapshotID}}}, nil
		},
		Tools:          func(context.Context, RoleBinding) ([]tools.Tool, error) { return []tools.Tool{}, nil },
		ValidateResult: func(context.Context, RoleBinding, *contract.RoleResult) error { return nil },
		Cleanup:        func(context.Context, RoleBinding) error { return nil },
	}
	ports.Model = func(context.Context, string, int) (RoleModel, error) {
		return RoleModel{ModelIdentity: "openai/fixture", OutputTokens: 1024, Caller: factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
			calls.Add(1)
			if role == "fuzzer" {
				seedFactoryRun(f, result)
			}
			return factoryFinish(t, result), nil
		})}, nil
	}
	return f, snapshotID, ports, result, calls
}

// The fixture emulates authoritative adapter observations, not model claims.
func seedFactoryRun(f fixture, result contract.RoleResult) {
	var data roles.FuzzerData
	_ = json.Unmarshal(result.Data, &data)
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	v := f.store.docs[f.id]
	for kind, refs := range map[string][]string{"operation": data.OperationRefs, "campaign": data.CampaignRefs, "run": data.RunRefs} {
		for _, id := range refs {
			actionID, linkID := uuid.NewString(), uuid.NewString()
			v.Document.Actions[actionID] = contract.Action{ID: actionID, StepID: f.steps[0].ID, Kind: "campaign_start", Status: "completed"}
			v.Document.Resources[linkID] = contract.Resource{ID: linkID, ActionID: actionID, Kind: kind, ResourceID: id, Status: "terminal"}
		}
	}
	f.store.docs[f.id] = v
}

func TestRoleFactoryFourRolesCommitProvenance(t *testing.T) {
	for _, role := range []string{"recon", "fuzzer", "triage", "reporter"} {
		t.Run(role, func(t *testing.T) {
			f, _, ports, _, calls := roleFactoryFixture(t, role)
			var checked atomic.Int32
			ports.ValidateResult = func(_ context.Context, b RoleBinding, r *contract.RoleResult) error {
				checked.Add(1)
				if b.RoleID != role || r.Outcome != "ready" {
					t.Error("wrong binding")
				}
				return nil
			}
			factory, err := NewRoleFactory(f.service, ports, RoleFactoryOptions{ContextTokens: 16384})
			if err != nil {
				t.Fatal(err)
			}
			req := DelegateRoleRequest{TaskID: f.id, PlanVersion: 1, StepID: f.steps[0].ID}
			observation, err := factory.DelegateRole(context.Background(), req)
			if err != nil || observation.Status != "completed" || observation.ResultRef == nil || observation.Error != nil || calls.Load() != 1 || checked.Load() != 2 {
				t.Fatal("uncommitted or invalid completion", observation, err, calls.Load(), checked.Load())
			}
			v, _ := f.service.Get(context.Background(), f.id)
			d := v.Document.Delegations[observation.DelegationID]
			e := d.Execution
			if e == nil || e.RoleID != role || e.BackendID != "local" || e.ModelIdentity != "openai/fixture" || !validID(e.ClaimID) || !digestString(e.ProfileSHA256) {
				t.Fatal("provenance lost", e)
			}
			sum := sha256.Sum256(e.Input)
			if hex.EncodeToString(sum[:]) != e.InputSHA256 {
				t.Fatal("input changed")
			}
			input, parseErr := roles.ParseInput(role, e.Input)
			if parseErr != nil || input.TaskGoal != v.Document.Task.Goal || input.Objective != f.steps[0].Objective {
				t.Fatal("sealed role input lost the task goal or assigned objective", parseErr)
			}
			accepted := AcceptDelegationRequest{PlanVersion: 1, StepID: f.steps[0].ID, Execution: e}
			if err := validateExecution(&v.Document, accepted); err != nil {
				t.Fatal("current goal context failed admission", err)
			}
			changed := v.Document
			changed.Task.Goal = "A different user goal"
			if err := validateExecution(&changed, accepted); !errors.Is(err, contract.ErrInvalid) {
				t.Fatal("stale task goal context passed the acceptance fence", err)
			}
			if _, err = factory.DelegateRole(context.Background(), req); err != nil || calls.Load() != 1 || checked.Load() != 2 || v.Document.Task.Usage.ChildLaunches != 1 {
				t.Fatal("duplicate launched", err)
			}
		})
	}
}

func TestRoleFactoryCandidatePreflightKeepsMandatoryFinalValidation(t *testing.T) {
	f, _, ports, _, calls := roleFactoryFixture(t, "recon")
	checks := 0
	ports.ValidateResult = func(context.Context, RoleBinding, *contract.RoleResult) error {
		checks++
		if checks == 1 {
			return nil
		}
		return contract.ErrRoleResult
	}
	factory, err := NewRoleFactory(f.service, ports, RoleFactoryOptions{ContextTokens: 16384})
	if err != nil {
		t.Fatal(err)
	}
	req := DelegateRoleRequest{TaskID: f.id, PlanVersion: 1, StepID: f.steps[0].ID}
	observed, err := factory.DelegateRole(context.Background(), req)
	if err != nil || observed.Status != "failed" || observed.ResultRef != nil || observed.Error == nil || observed.Error.Code != "INVALID_ROLE_RESULT" || checks != 2 || calls.Load() != 1 {
		t.Fatal("candidate preflight replaced the final host postcondition", err, checks, calls.Load())
	}
	again, err := factory.DelegateRole(context.Background(), req)
	if err != nil || again.DelegationID != observed.DelegationID || checks != 2 || calls.Load() != 1 {
		t.Fatal("final rejection replayed inference or a claim", err)
	}
}

func TestRoleFactoryVerifierCannotRewriteValidatedCandidate(t *testing.T) {
	for _, role := range []string{"recon", "fuzzer", "triage", "reporter"} {
		t.Run(role, func(t *testing.T) {
			f, _, ports, expected, calls := roleFactoryFixture(t, role)
			var checked atomic.Int32
			ports.ValidateResult = func(_ context.Context, _ RoleBinding, candidate *contract.RoleResult) error {
				checked.Add(1)
				if candidate.Outcome != "ready" {
					t.Error("verifier received another verifier's mutation")
				}
				candidate.SchemaVersion = 0
				candidate.Outcome, candidate.Summary = "invalid", "verifier must not publish this"
				candidate.Data[0] = '!'
				return nil
			}
			factory, err := NewRoleFactory(f.service, ports, RoleFactoryOptions{ContextTokens: 16384})
			if err != nil {
				t.Fatal(err)
			}
			observed, err := factory.DelegateRole(context.Background(), DelegateRoleRequest{TaskID: f.id, PlanVersion: 1, StepID: f.steps[0].ID})
			if err != nil || observed.Status != "completed" || checked.Load() != 2 || calls.Load() != 1 {
				t.Fatal("verifier affected candidate", observed, err)
			}
			view, err := f.service.Get(context.Background(), f.id)
			if err != nil {
				t.Fatal(err)
			}
			saved := view.Document.Delegations[observed.DelegationID].Result
			if saved == nil || string(factoryJSON(t, saved)) != string(factoryJSON(t, expected)) {
				t.Fatal("validated result was rewritten")
			}
		})
	}
}

func TestRoleFactoryInvalidCandidatesNeverComplete(t *testing.T) {
	for _, mode := range []string{"schema", "unowned_refs", "postcondition", "early_run"} {
		t.Run(mode, func(t *testing.T) {
			role := "recon"
			if mode == "unowned_refs" || mode == "early_run" {
				role = "fuzzer"
			}
			f, _, ports, result, calls := roleFactoryFixture(t, role)
			if mode == "schema" {
				result.Data = json.RawMessage(`{"PRIVATE_RESULT":"ignored"}`)
			}
			if mode == "early_run" {
				var data roles.FuzzerData
				_ = json.Unmarshal(result.Data, &data)
				data.CompletionCondition = "run_started"
				data.PendingObservation = true
				result.Data = factoryJSON(t, data)
				prepare := ports.Prepare
				ports.Prepare = func(ctx context.Context, p RolePreparation) (roles.RoleInput, error) {
					in, err := prepare(ctx, p)
					in.CompletionCondition = "run_started"
					return in, err
				}
			}
			ports.Model = func(context.Context, string, int) (RoleModel, error) {
				return RoleModel{Caller: factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
					calls.Add(1)
					return factoryFinish(t, result), nil
				}), ModelIdentity: "openai/fixture", OutputTokens: 1024}, nil
			}
			var cleanups atomic.Int32
			ports.Cleanup = func(context.Context, RoleBinding) error { cleanups.Add(1); return nil }
			if mode == "postcondition" {
				ports.ValidateResult = func(context.Context, RoleBinding, *contract.RoleResult) error {
					return errors.New("PRIVATE_VERIFIER_FAILURE")
				}
			}
			factory, _ := NewRoleFactory(f.service, ports, RoleFactoryOptions{ContextTokens: 16384})
			observation, err := factory.DelegateRole(context.Background(), DelegateRoleRequest{TaskID: f.id, PlanVersion: 1, StepID: f.steps[0].ID})
			if err != nil || observation.Status != "failed" || observation.Error == nil || observation.Error.Code != "INVALID_ROLE_RESULT" || observation.ResultRef != nil || cleanups.Load() != 1 {
				t.Fatal("invalid candidate succeeded", observation, err, cleanups.Load())
			}
			raw := string(factoryJSON(t, observation))
			if strings.Contains(raw, "PRIVATE_") {
				t.Fatal("private data leaked", raw)
			}
		})
	}
}

func TestRoleFactoryRejectsUnboundSourcesBeforeAcceptance(t *testing.T) {
	for _, role := range []string{"recon", "reporter"} {
		t.Run(role, func(t *testing.T) {
			f, _, ports, _, calls := roleFactoryFixture(t, role)
			ports.Prepare = func(context.Context, RolePreparation) (roles.RoleInput, error) {
				return roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: f.constraints}}}, nil
			}
			factory, _ := NewRoleFactory(f.service, ports, RoleFactoryOptions{ContextTokens: 16384})
			if _, err := factory.DelegateRole(context.Background(), DelegateRoleRequest{TaskID: f.id, PlanVersion: 1, StepID: f.steps[0].ID}); err == nil {
				t.Fatal("constraints used as role input")
			}
			v, _ := f.service.Get(context.Background(), f.id)
			if calls.Load() != 0 || len(v.Document.Delegations) != 0 || v.Document.Task.Usage.ChildLaunches != 0 {
				t.Fatal("unbound source dispatched")
			}
		})
	}
}

func TestRoleFactoryNeedsInputRetainsQuestion(t *testing.T) {
	f, _, ports, result, _ := roleFactoryFixture(t, "recon")
	result.Outcome = "needs_input"
	result.Questions = []string{"Which selected operation is required?"}
	ports.Model = func(context.Context, string, int) (RoleModel, error) {
		return RoleModel{Caller: factoryCaller(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
			return factoryFinish(t, result), nil
		}), ModelIdentity: "openai/fixture", OutputTokens: 1024}, nil
	}
	factory, _ := NewRoleFactory(f.service, ports, RoleFactoryOptions{ContextTokens: 16384})
	observation, err := factory.DelegateRole(context.Background(), DelegateRoleRequest{TaskID: f.id, PlanVersion: 1, StepID: f.steps[0].ID})
	if err != nil || observation.Status != "needs_input" {
		t.Fatal(observation, err)
	}
	v, _ := f.service.Get(context.Background(), f.id)
	if v.Document.Task.State != contract.WaitingUser || unansweredQuestions(&v.Document) != 1 {
		t.Fatal("question not retained")
	}
}

func TestRoleFactoryRequiresCompletePorts(t *testing.T) {
	f, _, ports, _, _ := roleFactoryFixture(t, "recon")
	ports.ValidateResult = nil
	if _, err := NewRoleFactory(f.service, ports, RoleFactoryOptions{ContextTokens: 16384}); !errors.Is(err, contract.ErrInvalid) {
		t.Fatal("missing verifier accepted", err)
	}
}
