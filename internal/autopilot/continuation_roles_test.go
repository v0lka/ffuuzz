package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

func completeQuestionBinding(t *testing.T, f fixture, b RoleBinding, result contract.RoleResult) {
	t.Helper()
	lease := &controlLease{service: f.service}
	lease.active.Store(true)
	defer lease.active.Store(false)
	ctx := context.WithValue(context.Background(), controlLeaseKey{}, lease)
	view, _ := f.service.Get(ctx, f.id)
	d := view.Document.Delegations[b.DelegationID]
	if _, err := f.service.CompleteDelegation(ctx, CompleteDelegationRequest{Command: f.cmd("bound-question-" + d.ID), DelegationID: d.ID, DispatchID: d.Execution.ClaimID, Status: "needs_input", Result: &result}); err != nil {
		t.Fatal(err)
	}
}

// These are actual FuzzerHost action/resource transitions over authoritative
// fixture ports, not invented Recon actions. No target HTTP adapter is installed.
func fuzzerContinuationFixture(t *testing.T, started bool) (fixture, RoleBinding, *FuzzerHost, *fuzzerBackend, ContinueStepRequest) {
	t.Helper()
	f, b, host, backend := fuzzerFixture(t, "run_terminal")
	freezeFuzzer(t, host, b, backend)
	if _, err := host.create(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	if started {
		if _, err := host.start(context.Background(), b); err != nil {
			t.Fatal(err)
		}
	}
	if err := host.Cleanup(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	view, _, err := host.state(context.Background(), b)
	if err != nil {
		t.Fatal(err)
	}
	if stepHasWork(&view.Document, b.StepID) {
		t.Fatal("effectful fixture failed to reconcile")
	}
	state := view.Document.FuzzerSteps[b.StepID]
	data := roles.FuzzerData{OperationRefs: []string{state.CreateOperationID}, CampaignRefs: []string{state.CampaignID}, RunRefs: []string{}, StatisticsRefs: []string{}, FindingRefs: []string{}, CompletionCondition: "run_terminal"}
	if state.RunID != "" {
		data.OperationRefs = append(data.OperationRefs, state.StartOperationID)
		data.RunRefs = append(data.RunRefs, state.RunID)
		data.StatisticsRefs = append(data.StatisticsRefs, state.RunID)
	}
	result := contract.RoleResult{SchemaVersion: 1, Outcome: "needs_input", Summary: "The known accepted work is settled; the next analysis needs clarification.", Data: factoryJSON(t, data), Limitations: []string{}, Questions: []string{"Which selected operation should be inspected?"}}
	if err := host.ValidateResult(context.Background(), b, &result); err != nil {
		t.Fatal("typed effectful question failed host validation", err)
	}
	completeQuestionBinding(t, f, b, result)
	req := continuationAnswer(t, f, b.DelegationID)
	return f, b, host, backend, req
}

func continuationModelInput(request spark.ChatRequest) (roles.Input, bool) {
	for _, m := range request.Messages {
		if m.Role == "user" {
			start, end := strings.IndexByte(m.Content, '{'), strings.LastIndexByte(m.Content, '}')
			var input roles.Input
			if start >= 0 && end >= start && json.Unmarshal([]byte(m.Content[start:end+1]), &input) == nil && input.RoleID != "" {
				return input, true
			}
		}
	}
	return roles.Input{}, false
}

func TestContinueEffectfulFuzzerRequiresApprovalAndSealsFreshNativeInput(t *testing.T) {
	for _, started := range []bool{false, true} {
		t.Run(map[bool]string{false: "created_only", true: "known_stopped_run"}[started], func(t *testing.T) {
			f, old, host, backend, req := fuzzerContinuationFixture(t, started)
			before, _ := f.service.Get(context.Background(), f.id)
			if _, err := f.service.ContinueStep(context.Background(), req); !errors.Is(err, contract.ErrPermission) {
				t.Fatal("effectful Fuzzer silently resumed", err)
			}
			req.AcknowledgePreviousEffects = true
			receipt, err := f.service.ContinueStep(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			backend.mu.Lock()
			creates, starts, stops := backend.creates, backend.starts, backend.stops
			backend.mu.Unlock()
			if creates != 1 || starts != map[bool]int{false: 0, true: 1}[started] {
				t.Fatal("Continue dispatched an effect", creates, starts)
			}
			calls := 0
			ports := RolePorts{Prepare: host.Prepare, Tools: host.Tools, ValidateResult: host.ValidateResult, Cleanup: host.Cleanup, Model: func(context.Context, string, int) (RoleModel, error) {
				return RoleModel{ModelIdentity: "openai/fixture", OutputTokens: 1024, Caller: factoryCaller(func(_ context.Context, r spark.ChatRequest) (*spark.ChatResponse, error) {
					calls++
					input, ok := continuationModelInput(r)
					if !ok || input.StepID != receipt.EntityID || input.Continuation == nil || input.Continuation.QuestionDelegationID != old.DelegationID || len(input.Continuation.Clarifications) != 1 || input.Continuation.Clarifications[0].Answer != "Inspect the first selected operation; keep the approved scope." {
						return nil, errors.New("Fuzzer continuation lost its exact host clarification")
					}
					result := contract.RoleResult{SchemaVersion: 1, Outcome: "partial", Summary: "Fresh clarified invocation has not requested another target run.", Data: factoryJSON(t, roles.FuzzerData{OperationRefs: []string{}, CampaignRefs: []string{}, RunRefs: []string{}, StatisticsRefs: []string{}, FindingRefs: []string{}, CompletionCondition: "run_terminal"}), Limitations: []string{"No new run was requested by this invocation."}, Questions: []string{}}
					return factoryFinish(t, result), nil
				})}, nil
			}}
			factory, err := NewRoleFactory(f.service, ports, RoleFactoryOptions{ContextTokens: 32768})
			if err != nil {
				t.Fatal(err)
			}
			observed, err := factory.DelegateRole(context.Background(), DelegateRoleRequest{TaskID: f.id, PlanVersion: 2, StepID: receipt.EntityID})
			if err != nil || observed.Status != "partial" || calls != 1 {
				t.Fatal("fresh native clarified Fuzzer did not preserve its actual outcome", observed, err, calls)
			}
			after, _ := f.service.Get(context.Background(), f.id)
			if after.Document.Delegations[old.DelegationID].Execution.ClaimID != before.Document.Delegations[old.DelegationID].Execution.ClaimID || after.Document.Delegations[old.DelegationID].Status != "needs_input" || after.Document.FuzzerSteps[old.StepID].CampaignID != before.Document.FuzzerSteps[old.StepID].CampaignID {
				t.Fatal("continuation rewrote original Fuzzer ownership")
			}
			newDelegation, _ := findDelegation(&after.Document, receipt.EntityID)
			sealed, err := roles.ParseInput("fuzzer", newDelegation.Execution.Input)
			if err != nil || sealed.Continuation == nil || fuzzerDigest(newDelegation.Execution.Input) != newDelegation.Execution.InputSHA256 {
				t.Fatal("clarifications were not sealed before inference", err)
			}
			backend.mu.Lock()
			defer backend.mu.Unlock()
			if backend.creates != creates || backend.starts != starts || backend.stops != stops {
				t.Fatal("new invocation reused or repeated the old Fuzzer effect")
			}
		})
	}
}

func TestContinueTriageKeepsFuzzerDependencyAndUsesFreshClarifiedNativeRole(t *testing.T) {
	f, old, host, backend := triageFixture(t)
	candidate := triageCandidate(t, backend)
	candidate.Outcome = "needs_input"
	candidate.Questions = []string{"Which selected operation should be inspected?"}
	if err := host.ValidateResult(context.Background(), old, candidate); err != nil {
		t.Fatal(err)
	}
	completeQuestionBinding(t, f, old, *candidate)
	req := continuationAnswer(t, f, old.DelegationID)
	r, err := f.service.ContinueStep(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if len(view.Document.Steps[r.EntityID].DependsOn) != 1 || view.Document.Steps[r.EntityID].DependsOn[0] != f.steps[0].DependsOn[0] {
		t.Fatal("Triage continuation rewrote the completed producer")
	}
	calls := 0
	ports := RolePorts{Prepare: host.Prepare, Tools: host.Tools, ValidateResult: host.ValidateResult, Cleanup: host.Cleanup, Model: func(context.Context, string, int) (RoleModel, error) {
		return RoleModel{ModelIdentity: "openai/fixture", OutputTokens: 2048, Caller: factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
			calls++
			input, ok := continuationModelInput(request)
			if !ok || input.RoleID != "triage" || input.Continuation == nil || len(input.Continuation.Clarifications) != 1 || input.Continuation.Clarifications[0].OriginDelegationID != old.DelegationID {
				return nil, errors.New("Triage did not receive its own answered question")
			}
			return factoryFinish(t, *triageCandidate(t, backend)), nil
		})}, nil
	}}
	factory, err := NewRoleFactory(f.service, ports, RoleFactoryOptions{ContextTokens: 32768})
	if err != nil {
		t.Fatal(err)
	}
	observed, err := factory.DelegateRole(context.Background(), DelegateRoleRequest{TaskID: f.id, PlanVersion: 2, StepID: r.EntityID})
	if err != nil || observed.Status != "completed" || calls != 1 {
		t.Fatal("native clarified Triage did not pass actual host validation", observed, err)
	}
	view, _ = f.service.Get(context.Background(), f.id)
	if !continuationCovered(&view.Document, old.StepID) || view.Document.Delegations[old.DelegationID].Status != "needs_input" || len(view.Document.Actions) != 0 {
		t.Fatal("Triage continuation erased history or created replay work")
	}
}

func TestWaitingContinuationDoesNotOrphanIndependentFuzzerObserver(t *testing.T) {
	f, fuzzer, host, backend := fuzzerFixture(t, "run_started")
	freezeFuzzer(t, host, fuzzer, backend)
	if _, err := host.create(context.Background(), fuzzer); err != nil {
		t.Fatal(err)
	}
	if _, err := host.start(context.Background(), fuzzer); err != nil {
		t.Fatal(err)
	}
	ready := fuzzerCandidate(t, host, fuzzer, "run_started")
	if err := host.ValidateResult(context.Background(), fuzzer, &ready); err != nil {
		t.Fatal(err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	d := view.Document.Delegations[fuzzer.DelegationID]
	lease := &controlLease{service: f.service}
	lease.active.Store(true)
	defer lease.active.Store(false)
	ctx := context.WithValue(context.Background(), controlLeaseKey{}, lease)
	if _, err := f.service.CompleteDelegation(ctx, CompleteDelegationRequest{Command: f.cmd("started-ready"), DelegationID: d.ID, DispatchID: d.Execution.ClaimID, Status: "completed", Result: &ready}); err != nil {
		t.Fatal(err)
	}
	triage := contract.Step{ID: uuid.NewString(), Role: "triage", Objective: "Review the independently observed exact run", Input: factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "step_result", StepID: fuzzer.StepID}}}), DependsOn: []string{fuzzer.StepID}, Required: true}
	view, _ = f.service.Get(context.Background(), f.id)
	plan := copyJSON(*currentPlan(&view.Document))
	plan.Version++
	plan.Steps = append(plan.Steps, triage)
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("add-triage-plan"), Plan: plan}); err != nil {
		t.Fatal(err)
	}
	child, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("triage-question-child"), PlanVersion: 2, StepID: triage.ID})
	if err != nil {
		t.Fatal(err)
	}
	question := contract.RoleResult{SchemaVersion: 1, Outcome: "needs_input", Summary: "An exact user choice is needed while the existing run is observed.", Data: factoryJSON(t, roles.TriageData{FindingRefs: []string{}, EvidenceRefs: []string{}, AttemptRefs: []string{}, Assessments: []roles.Assessment{}}), Limitations: []string{}, Questions: []string{"Which existing run should be reviewed?"}}
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("triage-question"), DelegationID: child.EntityID, Status: "needs_input", Result: &question}); err != nil {
		t.Fatal(err)
	}
	view, _ = f.service.Get(context.Background(), f.id)
	questions, _, known := continuationQuestions(&view.Document, view.Document.Delegations[child.EntityID])
	if !known || len(questions) != 1 {
		t.Fatal("missing exact Triage question")
	}
	// With no planner installed, Answer can only persist the explicit reply.
	// The existing observer must continue independently of Workspace wakeups.
	w := &Workspace{service: f.service}
	answer, err := w.Answer(context.Background(), f.id, "waiting-answer", contract.AutopilotAnswerRequest{ExpectedRevision: view.Document.Task.Revision, QuestionID: questions[0].ID, Text: "Review only the existing approved run."})
	if err != nil {
		t.Fatal(err)
	}
	view, _ = f.service.Get(context.Background(), f.id)
	option := w.continuationOption(&view.Document, triage.ID, false)
	if view.Document.Task.State != contract.WaitingUser || option == nil || option.Ready || option.Blocker != "WORK_PENDING" {
		t.Fatal("active run did not block explicit continuation", option)
	}
	backend.mu.Lock()
	backend.run.Status = "FINISHED"
	backend.mu.Unlock()
	wait, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for {
		view, _ = f.service.Get(wait, f.id)
		option = w.continuationOption(&view.Document, triage.ID, false)
		if option != nil && option.Ready && f.service.reportQuiescent(wait, &view.Document) == nil {
			break
		}
		select {
		case <-wait.Done():
			t.Fatal("waiting for a user decision orphaned the existing run observer", option)
		case <-time.After(time.Millisecond):
		}
	}
	if view.Document.Task.State != contract.WaitingUser || view.Document.FuzzerSteps[fuzzer.StepID].ObservationPending || stepHasWork(&view.Document, fuzzer.StepID) {
		t.Fatal("observation resumed inference or left settled work active")
	}
	if _, err := f.service.ContinueStep(context.Background(), ContinueStepRequest{Command: f.cmd("continue-after-observer"), StepID: triage.ID, DelegationID: child.EntityID, AnswerIDs: []string{answer.Receipt.EntityID}}); err != nil {
		t.Fatal("settled observation did not release continuation", err)
	}
	backend.mu.Lock()
	defer backend.mu.Unlock()
	if backend.creates != 1 || backend.starts != 1 || backend.stops != 0 {
		t.Fatal("waiting/answer/continue repeated or stopped target work", backend.creates, backend.starts, backend.stops)
	}
}
