package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
)

type fuzzerBackend struct {
	mu                        sync.Mutex
	operations                map[string]FuzzerOperation
	run                       FuzzerRun
	selected, finding         string
	creates, starts, stops    int
	failedPreparation         bool
	readFailure, stopFailure  bool
	panicRead, blockOperation bool
	startBefore               func(context.Context, string, string) (context.Context, error)
}

func fuzzerFixture(t *testing.T, condition string) (fixture, RoleBinding, *FuzzerHost, *fuzzerBackend) {
	t.Helper()
	f := foundation(t, false, 1)
	f.service.budgets = &admissionStore{}
	f.steps[0].Role = "fuzzer"
	f.constraints = addPolicy(t, f, strings.Replace(fixturePolicy, `"recon":["inspect_inputs"]`, `"fuzzer":["get_mutation_catalog","validate_campaign_draft","create_campaign","start_campaign","get_campaign_status","get_campaign_run","wait_campaign_run","list_findings","stop_campaign"]`, 1))
	snapshot := uuid.NewString()
	if err := f.service.PutSnapshot(context.Background(), contract.Snapshot{ID: snapshot, TaskID: f.id, Kind: "input", Content: []byte(`{"selected":true}`), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SelectInputs(context.Background(), SelectInputsRequest{Command: f.cmd("selected"), InputRefs: []string{snapshot}, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	f.steps[0].Input = factoryJSON(t, PlanStepInput{InputSources: []InputBinding{{Kind: "snapshot", ID: snapshot}}, CompletionCondition: condition})
	if _, err := f.service.ProposePlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	input := roles.Input{SchemaVersion: 1, TaskID: f.id, StepID: f.steps[0].ID, RoleID: "fuzzer", PlanVersion: 1, Objective: f.steps[0].Objective, ConstraintsRef: f.constraints, Input: roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: snapshot}}, CompletionCondition: condition}}
	raw := factoryJSON(t, input)
	d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("delegate"), StepID: f.steps[0].ID, PlanVersion: 1, Execution: &contract.DelegationExecution{ClaimID: uuid.NewString(), RoleID: "fuzzer", BackendID: "local", ModelIdentity: "openai/fixture", ProfileSHA256: strings.Repeat("a", 64), InputSHA256: fuzzerDigest(raw), Input: raw}})
	if err != nil {
		t.Fatal(err)
	}
	binding := RoleBinding{TaskID: f.id, DelegationID: d.EntityID, StepID: f.steps[0].ID, RoleID: "fuzzer", PlanVersion: 1, Input: input}
	backend := &fuzzerBackend{operations: map[string]FuzzerOperation{}, selected: uuid.NewString(), finding: uuid.NewString()}
	ports := FuzzerPorts{
		Input: func(context.Context, RoleBinding) (FuzzerInputInfo, error) {
			return FuzzerInputInfo{OperationRefs: []string{backend.selected}, MissingInputs: []string{}}, nil
		},
		ValidateDraft: func(_ context.Context, _ RoleBinding, req FuzzerDraftRequest) (FuzzerFrozenDraft, error) {
			return FuzzerFrozenDraft{Content: []byte(`{"frozen":"PRIVATE"}`), OperationRefs: append([]string{}, req.OperationRefs...), CredentialRefs: []string{}}, nil
		},
		Create: func(_ context.Context, _ RoleBinding, action contract.Action, _ FuzzerFrozenDraft) (FuzzerOperation, error) {
			backend.mu.Lock()
			defer backend.mu.Unlock()
			if old, ok := backend.operations[action.RequestKey]; ok {
				return old, nil
			}
			backend.creates++
			op := FuzzerOperation{ID: uuid.NewString(), CampaignID: uuid.NewString(), Status: "COMPLETED"}
			backend.operations[action.RequestKey] = op
			backend.operations[op.ID] = op
			return op, nil
		},
		Start: func(ctx context.Context, _ RoleBinding, action contract.Action, _ FuzzerFrozenDraft, campaign string, before func(context.Context, string, string) (context.Context, error)) (FuzzerOperation, error) {
			backend.mu.Lock()
			if old, ok := backend.operations[action.RequestKey]; ok {
				backend.mu.Unlock()
				return old, nil
			}
			backend.starts++
			id := uuid.NewString()
			op := FuzzerOperation{ID: id, RunID: id, CampaignID: campaign, Status: "QUEUED"}
			backend.operations[action.RequestKey] = op
			backend.operations[id] = op
			backend.startBefore = before
			backend.mu.Unlock()
			if _, err := before(ctx, id, id); err != nil {
				return op, err
			}
			backend.mu.Lock()
			op.Status = "COMPLETED"
			if backend.failedPreparation {
				op.Status = "FAILED"
			} else {
				backend.run = FuzzerRun{ID: id, CampaignID: campaign, Status: "RUNNING", Started: true}
			}
			backend.operations[id] = op
			backend.operations[action.RequestKey] = op
			backend.mu.Unlock()
			return op, nil
		},
		Operation: func(ctx context.Context, id string) (FuzzerOperation, error) {
			backend.mu.Lock()
			blocked := backend.blockOperation
			op, ok := backend.operations[id]
			backend.mu.Unlock()
			if blocked {
				<-ctx.Done()
				return FuzzerOperation{}, ctx.Err()
			}
			if !ok {
				return op, contract.ErrNotFound
			}
			return op, nil
		},
		Run: func(_ context.Context, campaign, run string) (FuzzerRun, error) {
			backend.mu.Lock()
			defer backend.mu.Unlock()
			if backend.panicRead {
				panic("private adapter panic")
			}
			if backend.readFailure {
				return FuzzerRun{}, errors.New("observation unavailable")
			}
			if backend.run.ID == "" {
				return FuzzerRun{}, contract.ErrNotFound
			}
			if backend.run.ID != run || backend.run.CampaignID != campaign {
				return FuzzerRun{}, contract.ErrConflict
			}
			return backend.run, nil
		},
		Findings: func(_ context.Context, campaign, run string, offset, limit int) (FuzzerFindingPage, error) {
			backend.mu.Lock()
			defer backend.mu.Unlock()
			if backend.run.ID != run || backend.run.CampaignID != campaign {
				return FuzzerFindingPage{}, contract.ErrPermission
			}
			refs := []string{}
			if offset == 0 {
				refs = append(refs, backend.finding)
			}
			return FuzzerFindingPage{FindingRefs: refs, Offset: offset, NextOffset: offset + len(refs)}, nil
		},
		Stop: func(context.Context, string, string) error {
			backend.mu.Lock()
			defer backend.mu.Unlock()
			backend.stops++
			if backend.stopFailure {
				return errors.New("stop acknowledgement unavailable")
			}
			if backend.run.ID != "" && !fuzzerRunTerminal(backend.run.Status) {
				backend.run.Status = "STOPPED"
			}
			return nil
		},
	}
	host, err := NewFuzzerHost(f.service, ports, FuzzerOptions{PollInterval: time.Millisecond, MaxWait: time.Second, CleanupTimeout: 100 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return f, binding, host, backend
}

func freezeFuzzer(t *testing.T, host *FuzzerHost, binding RoleBinding, backend *fuzzerBackend) FuzzerDraftRequest {
	t.Helper()
	req := FuzzerDraftRequest{OperationRefs: []string{backend.selected}, MaxTests: 2, Workers: 1, RPS: 1, DurationSeconds: 1, MutationCategories: []string{"headers"}}
	if _, err := host.freeze(context.Background(), binding, req); err != nil {
		t.Fatal(err)
	}
	return req
}

func fuzzerCandidate(t *testing.T, host *FuzzerHost, binding RoleBinding, condition string) contract.RoleResult {
	t.Helper()
	_, state, err := host.state(context.Background(), binding)
	if err != nil {
		t.Fatal(err)
	}
	return contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Exact owned run observed", Limitations: []string{}, Questions: []string{}, Data: factoryJSON(t, roles.FuzzerData{OperationRefs: []string{state.CreateOperationID, state.StartOperationID}, CampaignRefs: []string{state.CampaignID}, RunRefs: []string{state.RunID}, StatisticsRefs: []string{state.RunID}, FindingRefs: []string{}, CompletionCondition: condition, PendingObservation: condition == "run_started"})}
}

func TestFuzzerFrozenDraftAndIdempotentActions(t *testing.T) {
	f, b, h, backend := fuzzerFixture(t, "run_terminal")
	req := freezeFuzzer(t, h, b, backend)
	if _, err := h.freeze(context.Background(), b, req); err != nil {
		t.Fatal(err)
	}
	req.MaxTests++
	if _, err := h.freeze(context.Background(), b, req); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("frozen draft replaced", err)
	}
	for range 2 {
		if _, err := h.create(context.Background(), b); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		if _, err := h.start(context.Background(), b); err != nil {
			t.Fatal(err)
		}
	}
	backend.mu.Lock()
	creates, starts := backend.creates, backend.starts
	backend.run.Status = "FINISHED"
	backend.mu.Unlock()
	if creates != 1 || starts != 1 {
		t.Fatal("duplicate effects", creates, starts)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if _, run, err := h.observe(ctx, b, true); err != nil || run.Status != "FINISHED" {
		t.Fatal(run, err)
	}
	result := fuzzerCandidate(t, h, b, "run_terminal")
	if err := h.ValidateResult(ctx, b, &result); err != nil {
		t.Fatal(err)
	}
	v, _ := f.service.Get(ctx, f.id)
	if stepHasWork(&v.Document, b.StepID) || v.Document.FuzzerSteps[b.StepID].ObservationPending {
		t.Fatal("terminal work not settled")
	}
}

func TestFuzzerRunStartedKeepsOwnedObservationUntilTerminal(t *testing.T) {
	f, b, h, backend := fuzzerFixture(t, "run_started")
	freezeFuzzer(t, h, b, backend)
	if _, err := h.create(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	if _, err := h.start(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	result := fuzzerCandidate(t, h, b, "run_started")
	if err := h.ValidateResult(context.Background(), b, &result); err != nil {
		t.Fatal(err)
	}
	v, _ := f.service.Get(context.Background(), f.id)
	if !f.service.fuzzerStartedReady(&v.Document, b.StepID, &result) || !stepHasWork(&v.Document, b.StepID) {
		t.Fatal("early result lost durable obligation")
	}
	lease := &controlLease{service: f.service}
	lease.active.Store(true)
	defer lease.active.Store(false)
	ctx := context.WithValue(context.Background(), controlLeaseKey{}, lease)
	d := v.Document.Delegations[b.DelegationID]
	if _, err := f.service.CompleteDelegation(ctx, CompleteDelegationRequest{Command: f.cmd("completed-child"), DelegationID: d.ID, DispatchID: d.Execution.ClaimID, Status: "completed", Result: &result}); err != nil {
		t.Fatal(err)
	}
	v, _ = f.service.Get(context.Background(), f.id)
	if v.Document.Task.State != contract.Running || v.Document.Delegations[d.ID].Status != "completed" || !v.Document.FuzzerSteps[b.StepID].ObservationPending {
		t.Fatal("child completion completed task or dropped observer")
	}
	if _, err := f.service.Finalize(ctx, FinalizeRequest{Command: f.cmd("bad-finalize"), State: contract.Partial}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("active obligation allowed finalization", err)
	}
	backend.mu.Lock()
	backend.run.Status = "FINISHED"
	backend.mu.Unlock()
	wait, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for {
		v, _ = f.service.Get(wait, f.id)
		if !v.Document.FuzzerSteps[b.StepID].ObservationPending && !stepHasWork(&v.Document, b.StepID) {
			break
		}
		select {
		case <-wait.Done():
			t.Fatal("observation ended with child")
		case <-time.After(time.Millisecond):
		}
	}
}

func TestFuzzerPreparationFailureAndInventedResults(t *testing.T) {
	_, b, h, backend := fuzzerFixture(t, "run_terminal")
	freezeFuzzer(t, h, b, backend)
	backend.failedPreparation = true
	if _, err := h.create(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	if _, err := h.start(context.Background(), b); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if _, _, err := h.observe(ctx, b, true); err == nil || errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("preparation failure became infinite wait", err)
	}
	result := fuzzerCandidate(t, h, b, "run_terminal")
	if err := h.ValidateResult(ctx, b, &result); err == nil {
		t.Fatal("failed preparation accepted ready")
	}
}

func TestFuzzerStopAndShutdownDrainObserver(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(map[bool]string{false: "stop", true: "shutdown"}[shutdown], func(t *testing.T) {
			f, b, h, backend := fuzzerFixture(t, "run_started")
			freezeFuzzer(t, h, b, backend)
			if _, err := h.create(context.Background(), b); err != nil {
				t.Fatal(err)
			}
			if _, err := h.start(context.Background(), b); err != nil {
				t.Fatal(err)
			}
			if shutdown {
				f.service.BeginShutdown()
			} else {
				if _, err := f.service.Stop(context.Background(), f.cmd("stop")); err != nil {
					t.Fatal(err)
				}
			}
			if shutdown {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				if err := f.service.Close(ctx); err != nil {
					t.Fatal("observer did not drain", err)
				}
			}
			deadline := time.Now().Add(time.Second)
			for {
				backend.mu.Lock()
				stops := backend.stops
				backend.mu.Unlock()
				if stops > 0 {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("owned run not cancelled")
				}
				time.Sleep(time.Millisecond)
			}
		})
	}
}

func TestFuzzerToolsNeverExposePrivateDraft(t *testing.T) {
	_, b, h, backend := fuzzerFixture(t, "run_terminal")
	req := freezeFuzzer(t, h, b, backend)
	bound, err := h.Tools(context.Background(), b)
	if err != nil {
		t.Fatal(err)
	}
	if len(bound) != 9 {
		t.Fatal("tool matrix", len(bound))
	}
	for _, tool := range bound {
		if tool.Name() == "validate_campaign_draft" {
			raw, _ := json.Marshal(req)
			result, err := tool.Execute(context.Background(), raw)
			if err != nil || strings.Contains(result.Content, "PRIVATE") {
				t.Fatal("private draft leaked", result, err)
			}
		}
	}
}

func TestFuzzerCreateWaitsWithoutModelPolling(t *testing.T) {
	_, binding, host, backend := fuzzerFixture(t, "run_terminal")
	freezeFuzzer(t, host, binding, backend)
	create := host.ports.Create
	accepted := make(chan string, 1)
	host.ports.Create = func(ctx context.Context, b RoleBinding, a contract.Action, d FuzzerFrozenDraft) (FuzzerOperation, error) {
		op, err := create(ctx, b, a, d)
		backend.mu.Lock()
		op.Status = "QUEUED"
		backend.operations[op.ID] = op
		backend.mu.Unlock()
		accepted <- op.ID
		return op, err
	}
	type result struct {
		op  FuzzerOperation
		err error
	}
	done := make(chan result, 1)
	go func() { op, err := host.create(context.Background(), binding); done <- result{op, err} }()
	id := <-accepted
	select {
	case <-done:
		t.Fatal("creation acceptance returned before preparation completed")
	case <-time.After(10 * time.Millisecond):
	}
	backend.mu.Lock()
	op := backend.operations[id]
	op.Status = "COMPLETED"
	backend.operations[id] = op
	backend.mu.Unlock()
	select {
	case r := <-done:
		if r.err != nil || r.op.Status != "COMPLETED" {
			t.Fatal(r)
		}
	case <-time.After(time.Second):
		t.Fatal("creation waiter did not observe completion")
	}
}

func TestFuzzerLostCreateAcknowledgementRetainsExactOwnership(t *testing.T) {
	f, binding, host, backend := fuzzerFixture(t, "run_terminal")
	freezeFuzzer(t, host, binding, backend)
	create := host.ports.Create
	host.ports.Create = func(ctx context.Context, b RoleBinding, action contract.Action, d FuzzerFrozenDraft) (FuzzerOperation, error) {
		op, err := create(ctx, b, action, d)
		if err != nil {
			return op, err
		}
		if _, err = host.attach(ctx, b.TaskID, action, "operation", op.ID, ""); err != nil {
			return op, err
		}
		if _, err = host.attach(ctx, b.TaskID, action, "campaign", op.CampaignID, ""); err != nil {
			return op, err
		}
		return FuzzerOperation{}, errors.New("lost acknowledgement")
	}
	if _, err := host.create(context.Background(), binding); err == nil {
		t.Fatal("expected ambiguous response")
	}
	if err := host.Cleanup(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	v, _ := f.service.Get(context.Background(), f.id)
	if v.Document.FuzzerSteps[binding.StepID].CreateOperationID == "" || stepHasWork(&v.Document, binding.StepID) {
		t.Fatal("durable owned links lost during cleanup")
	}
	backend.mu.Lock()
	creates := backend.creates
	backend.mu.Unlock()
	if creates != 1 {
		t.Fatal("cleanup replayed create", creates)
	}
}

func TestFuzzerUnconfirmedObserverCleanupFencesOwnedWork(t *testing.T) {
	f, binding, host, backend := fuzzerFixture(t, "run_started")
	freezeFuzzer(t, host, binding, backend)
	if _, err := host.create(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	if _, err := host.start(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	backend.mu.Lock()
	backend.readFailure, backend.stopFailure = true, true
	backend.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for {
		view, err := f.service.Get(ctx, f.id)
		if err != nil {
			t.Fatal(err)
		}
		if hasUnknownWork(&view.Document) {
			if !view.Document.FuzzerSteps[binding.StepID].ObservationPending {
				t.Fatal("unknown effect lost durable obligation")
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("unconfirmed cleanup did not fence next work")
		case <-time.After(time.Millisecond):
		}
	}
}

func TestFuzzerLostStartAcknowledgementNeverCreatesAnotherRun(t *testing.T) {
	for _, linksOnly := range []bool{false, true} {
		t.Run(map[bool]string{false: "after_prepare", true: "after_owned_links"}[linksOnly], func(t *testing.T) {
			f, binding, host, backend := fuzzerFixture(t, "run_terminal")
			freezeFuzzer(t, host, binding, backend)
			if _, err := host.create(context.Background(), binding); err != nil {
				t.Fatal(err)
			}
			start := host.ports.Start
			host.ports.Start = func(ctx context.Context, b RoleBinding, a contract.Action, d FuzzerFrozenDraft, campaign string, before func(context.Context, string, string) (context.Context, error)) (FuzzerOperation, error) {
				if linksOnly {
					before = func(job context.Context, op, run string) (context.Context, error) {
						if _, err := host.attach(job, b.TaskID, a, "operation", op, ""); err != nil {
							return nil, err
						}
						if _, err := host.attach(job, b.TaskID, a, "run", campaign, run); err != nil {
							return nil, err
						}
						return job, nil
					}
				}
				if _, err := start(ctx, b, a, d, campaign, before); err != nil {
					return FuzzerOperation{}, err
				}
				return FuzzerOperation{}, errors.New("lost start acknowledgement")
			}
			if _, err := host.start(context.Background(), binding); err == nil {
				t.Fatal("expected ambiguous start")
			}
			if err := host.Cleanup(context.Background(), binding); err != nil {
				t.Fatal(err)
			}
			view, _ := f.service.Get(context.Background(), f.id)
			if stepHasWork(&view.Document, binding.StepID) || view.Document.FuzzerSteps[binding.StepID].RunID == "" {
				t.Fatal("unknown exact run lost during cleanup")
			}
			backend.mu.Lock()
			starts, stops := backend.starts, backend.stops
			backend.mu.Unlock()
			if starts != 1 || stops == 0 {
				t.Fatal("cleanup replayed or failed to cancel", starts, stops)
			}
		})
	}
}

func TestFuzzerObserverPanicKeepsUnknownOwnedWork(t *testing.T) {
	f, binding, host, backend := fuzzerFixture(t, "run_started")
	freezeFuzzer(t, host, binding, backend)
	if _, err := host.create(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	if _, err := host.start(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	backend.mu.Lock()
	backend.panicRead = true
	backend.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	for {
		view, err := f.service.Get(ctx, f.id)
		if err != nil {
			t.Fatal(err)
		}
		if hasUnknownWork(&view.Document) {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("observer panic did not retain uncertain ownership")
		case <-time.After(time.Millisecond):
		}
	}
}

func TestFuzzerShutdownCancelsBlockedOperationObservation(t *testing.T) {
	f, binding, host, backend := fuzzerFixture(t, "run_started")
	freezeFuzzer(t, host, binding, backend)
	if _, err := host.create(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	if _, err := host.start(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	backend.mu.Lock()
	backend.blockOperation = true
	backend.mu.Unlock()
	f.service.BeginShutdown()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := f.service.Close(ctx); err != nil {
		t.Fatal("blocked observer prevented bounded drain", err)
	}
	f.service.mu.Lock()
	remaining := len(f.service.fuzzerRuns)
	f.service.mu.Unlock()
	if remaining != 0 {
		t.Fatal("observer lease leaked")
	}
}

func TestFuzzerUnavailableInputsKeepSafeCategory(t *testing.T) {
	for _, reason := range []string{"missing", "expired"} {
		t.Run(reason, func(t *testing.T) {
			err := errors.Join(contract.ErrExecutionInputsUnavailable, errors.New("PRIVATE execution path or credential"))
			out := public(err)
			if !errors.Is(out, contract.ErrExecutionInputsUnavailable) || strings.Contains(out.Error(), "PRIVATE") {
				t.Fatal("input error exposed private details", out)
			}
			failure := roleFailure(out, "failed")
			if failure.Code != "INPUTS_UNAVAILABLE" || failure.Message != "Selected execution inputs are unavailable" || !validRoleFailure(failure) || failure.Retryable {
				t.Fatal("unavailable input became generic failure", failure)
			}
		})
	}
}

func TestFuzzerCatalogPagesWorstCaseMetadata(t *testing.T) {
	_, binding, host, _ := fuzzerFixture(t, "run_terminal")
	info := FuzzerInputInfo{OperationRefs: []string{}, Operations: []FuzzerOperationInfo{}, MissingInputs: []string{}, MutationCatalog: map[string][]string{"uri": {}, "header": {}, "json": {}, "param": {}}}
	for range 64 {
		ref := uuid.NewString()
		info.OperationRefs = append(info.OperationRefs, ref)
		info.Operations = append(info.Operations, FuzzerOperationInfo{Ref: ref, Origin: "https://" + strings.Repeat("a", 2040), Method: "GET", Path: strings.Repeat("/[segment]", 64)})
	}
	host.ports.Input = func(context.Context, RoleBinding) (FuzzerInputInfo, error) { return info, nil }
	bound, err := host.Tools(context.Background(), binding)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range bound {
		if tool.Name() == "get_mutation_catalog" {
			for _, raw := range []json.RawMessage{json.RawMessage(`{}`), json.RawMessage(`{"offset":60,"limit":4}`)} {
				result, err := tool.Execute(context.Background(), raw)
				if err != nil || len(result.Content) > 32<<10 {
					t.Fatal("catalog page exceeded bounded output", err)
				}
				var page struct {
					Input FuzzerInputInfo `json:"input"`
					Total int             `json:"total"`
					Next  int             `json:"next_offset"`
				}
				if err := json.Unmarshal([]byte(result.Content), &page); err != nil || len(page.Input.Operations) != 4 || len(page.Input.OperationRefs) != 64 || page.Total != 64 {
					t.Fatal("catalog page lost inventory identity", err)
				}
			}
		}
	}
}

func TestFuzzerLostDurableCleanupFenceBlocksReadmission(t *testing.T) {
	f, binding, host, backend := fuzzerFixture(t, "run_started")
	var deny atomic.Bool
	f.store.saveHook = func(context.Context) error {
		if deny.Load() {
			return errors.New("storage acknowledgement unavailable")
		}
		return nil
	}
	freezeFuzzer(t, host, binding, backend)
	if _, err := host.create(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	if _, err := host.start(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	deny.Store(true)
	backend.mu.Lock()
	backend.readFailure, backend.stopFailure = true, true
	backend.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	key := f.id + "/" + binding.StepID
	for {
		f.service.mu.Lock()
		run := f.service.fuzzerRuns[key]
		uncertain := run != nil && run.uncertain
		finished := false
		if run != nil {
			select {
			case <-run.done:
				finished = true
			default:
			}
		}
		f.service.mu.Unlock()
		if uncertain && finished {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("lost durable cleanup did not retain local fence")
		case <-time.After(time.Millisecond):
		}
	}
	deny.Store(false)
	if _, err := f.service.TaskContext(context.Background(), f.id); !errors.Is(err, contract.ErrInterrupted) {
		t.Fatal("restored storage reopened unresolved run", err)
	}
	if _, err := f.service.AcceptAction(context.Background(), AcceptActionRequest{Command: f.cmd("blocked-direct-action"), StepID: binding.StepID, Kind: "campaign_start"}); !errors.Is(err, contract.ErrInterrupted) {
		t.Fatal("direct command bypassed uncertain observer fence", err)
	}
	backend.mu.Lock()
	backend.readFailure, backend.stopFailure = false, false
	backend.mu.Unlock()
	if err := host.Cleanup(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.TaskContext(context.Background(), f.id); err != nil {
		t.Fatal("known terminal settlement retained stale local fence", err)
	}
}

func TestFuzzerDefaultWaitDoesNotShortenApprovedTask(t *testing.T) {
	f, _, host, _ := fuzzerFixture(t, "run_terminal")
	defaults, err := NewFuzzerHost(f.service, host.ports, FuzzerOptions{})
	if err != nil {
		t.Fatal(err)
	}
	maximum := contract.DefaultLimits()
	maximum.DurationSeconds = 86400
	if !validLimits(maximum) || defaults.options.MaxWait < time.Duration(maximum.DurationSeconds)*time.Second {
		t.Fatal("default tool wait cuts off an approved task budget")
	}
}

func TestFuzzerFindingVerifierUsesExactRequestedSubset(t *testing.T) {
	_, binding, host, backend := fuzzerFixture(t, "run_terminal")
	freezeFuzzer(t, host, binding, backend)
	if _, err := host.create(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	if _, err := host.start(context.Background(), binding); err != nil {
		t.Fatal(err)
	}
	backend.mu.Lock()
	backend.run.Status = "FINISHED"
	backend.mu.Unlock()
	result := fuzzerCandidate(t, host, binding, "run_terminal")
	decoded, _ := roles.DecodeData("fuzzer", result.Data)
	data := decoded.(*roles.FuzzerData)
	data.FindingRefs = []string{backend.finding}
	result.Data = factoryJSON(t, data)
	verified := false
	host.ports.VerifyFindingRefs = func(_ context.Context, campaign, run string, refs []string) error {
		backend.mu.Lock()
		defer backend.mu.Unlock()
		if campaign != backend.run.CampaignID || run != backend.run.ID || len(refs) != 1 || refs[0] != backend.finding {
			return contract.ErrPermission
		}
		verified = true
		return nil
	}
	host.ports.Findings = func(context.Context, string, string, int, int) (FuzzerFindingPage, error) {
		t.Fatal("verifier scanned unrelated finding pages")
		return FuzzerFindingPage{}, contract.ErrInvalid
	}
	if err := host.ValidateResult(context.Background(), binding, &result); err != nil || !verified {
		t.Fatal("exact finding subset not verified", err)
	}
	data.FindingRefs = []string{uuid.NewString()}
	result.Data = factoryJSON(t, data)
	if err := host.ValidateResult(context.Background(), binding, &result); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("foreign finding accepted", err)
	}
}

func TestFuzzerPendingTerminalMarkerCannotBeBypassedByFinalize(t *testing.T) {
	f, binding, host, backend := fuzzerFixture(t, "run_started")
	freezeFuzzer(t, host, binding, backend)
	// Model the committed prefix of a terminal drain: child and all effects are
	// settled, but its final durable observation-marker acknowledgement was lost.
	f.store.mu.Lock()
	view := f.store.docs[f.id]
	d := view.Document.Delegations[binding.DelegationID]
	d.Status = "completed"
	view.Document.Delegations[d.ID] = d
	state := view.Document.FuzzerSteps[binding.StepID]
	state.ObservationPending = true
	view.Document.FuzzerSteps[binding.StepID] = state
	f.store.docs[f.id] = view
	f.store.mu.Unlock()
	if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("pending-marker-finalize"), State: contract.Partial}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("terminal resource prefix bypassed pending observation", err)
	}
}

func TestFuzzerObservedResultReferencesUseOwnedBackgroundIdentities(t *testing.T) {
	_, binding, host, backend := fuzzerFixture(t, "run_terminal")
	freezeFuzzer(t, host, binding, backend)
	created, err := host.create(context.Background(), binding)
	if err != nil {
		t.Fatal(err)
	}
	started, err := host.start(context.Background(), binding)
	if err != nil {
		t.Fatal(err)
	}
	refs, err := host.resultReferences(context.Background(), binding)
	if err != nil || len(refs.OperationRefs) != 2 || refs.OperationRefs[0] != created.ID || refs.OperationRefs[1] != started.ID || len(refs.RunRefs) != 1 || refs.RunRefs[0] != started.RunID || len(refs.CampaignRefs) != 1 || refs.CampaignRefs[0] != created.CampaignID || len(refs.StatisticsRefs) != 1 || refs.StatisticsRefs[0] != started.RunID || refs.CompletionCondition != "run_terminal" {
		t.Fatal("result references did not reflect exact owned journal", err)
	}
	for _, id := range refs.OperationRefs {
		if id == backend.selected {
			t.Fatal("input selector was advertised as a background operation")
		}
	}
	wrong := binding
	wrong.DelegationID = uuid.NewString()
	if _, err := host.resultReferences(context.Background(), wrong); err == nil {
		t.Fatal("foreign delegation read owned result references")
	}
}
