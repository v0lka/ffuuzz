package autopilot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/traffic"
	"github.com/google/uuid"
)

const attemptTrafficPolicy = `{"schema_version":1,"targets":[{"origin":"http://fixture.test","allow_paths":["/api"],"exclude_paths":["/api/private"],"methods":["GET"]}],"credentials":[],"tools":{"triage":["reproduce_finding"]},"redirects":"same_origin"}`

// Build a coherent accepted input and evidence snapshot before reserving work.
// Changing approval later must not replace any of these immutable references.
func attemptTrafficFoundation(t *testing.T) (fixture, *attemptMemoryStore, *admissionStore, ReserveAttemptRequest) {
	t.Helper()
	return attemptTrafficFoundationPolicy(t, attemptTrafficPolicy)
}

func attemptTrafficFoundationPolicy(t *testing.T, rawPolicy string) (fixture, *attemptMemoryStore, *admissionStore, ReserveAttemptRequest) {
	t.Helper()
	f, ledger, req := attemptFoundation(t)
	f.constraints = addPolicy(t, f, rawPolicy)
	f.store.mu.Lock()
	view := f.store.docs[f.id]
	view.Document.Task.ConstraintsRef = f.constraints
	view.Document.Task.ApprovedConstraintsRef = f.constraints
	view.Document.Plans[0].ConstraintsRef = f.constraints
	delegation := view.Document.Delegations[req.DelegationID]
	var input roles.Input
	if err := json.Unmarshal(delegation.Execution.Input, &input); err != nil {
		f.store.mu.Unlock()
		t.Fatal(err)
	}
	input.ConstraintsRef = f.constraints
	raw, err := json.Marshal(input)
	if err != nil {
		f.store.mu.Unlock()
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	delegation.Execution.Input, delegation.Execution.InputSHA256 = raw, hex.EncodeToString(sum[:])
	view.Document.Delegations[req.DelegationID] = delegation
	f.store.docs[f.id] = view
	previous := f.store.snapshots[f.id+req.Source.SnapshotID]
	f.store.mu.Unlock()
	var bundle attemptBundle
	if err := json.Unmarshal(previous.Content, &bundle); err != nil {
		t.Fatal(err)
	}
	bundle.ConstraintsRef = f.constraints
	raw, err = json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	req.Source.SnapshotID = uuid.NewString()
	if err := f.service.PutSnapshot(context.Background(), contract.Snapshot{ID: req.Source.SnapshotID, TaskID: f.id, Kind: "triage_evidence", Content: raw, ExpiresAt: previous.ExpiresAt}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := f.service.GetSnapshot(context.Background(), f.id, req.Source.SnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	req.Source.SnapshotSHA256 = snapshot.SHA256
	req.Command = f.cmd("attempt-traffic/reserve")
	budget := &admissionStore{}
	f.service.budgets = budget
	return f, ledger, budget, req
}

func claimedAttemptTraffic(t *testing.T) (fixture, *attemptMemoryStore, *admissionStore, *contract.ReproductionAttempt) {
	t.Helper()
	f, ledger, budget, req := attemptTrafficFoundation(t)
	record, err := f.service.ReserveReproductionAttempt(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	record, err = f.service.ClaimReproductionAttempt(context.Background(), AttemptRequest{Command: f.cmd("attempt-traffic/claim"), AttemptID: record.ID})
	if err != nil {
		t.Fatal(err)
	}
	return f, ledger, budget, record
}

func bindAttemptTraffic(t *testing.T, f fixture, record *contract.ReproductionAttempt) (context.Context, *traffic.HTTPGuard, func()) {
	t.Helper()
	ctx, release, err := f.service.BindReproductionTraffic(context.Background(), f.id, record.ID, record.ClaimID, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(release)
	guard := traffic.HTTPGuardFromContext(ctx)
	if guard == nil || guard.Context == nil || guard.Lane == nil {
		t.Fatal("attempt has no owned admission guard")
	}
	return ctx, guard, release
}

func attemptTrafficRequest(t *testing.T, method, path string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, "http://fixture.test"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}

func TestAttemptTrafficRejectsWrongOwnerClaimAndState(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*contract.Document, *contract.ReproductionAttempt)
	}{
		{"reserved", func(_ *contract.Document, r *contract.ReproductionAttempt) { r.State = contract.AttemptReserved }},
		{"unknown", func(_ *contract.Document, r *contract.ReproductionAttempt) { r.State = contract.AttemptUnknown }},
		{"completed", func(_ *contract.Document, r *contract.ReproductionAttempt) { r.State = contract.AttemptCompleted }},
		{"cancelled", func(_ *contract.Document, r *contract.ReproductionAttempt) { r.State = contract.AttemptCancelled }},
		{"cancel_requested", func(_ *contract.Document, r *contract.ReproductionAttempt) { r.CancelRequested = true }},
		{"old_epoch", func(_ *contract.Document, r *contract.ReproductionAttempt) { r.Epoch = uuid.NewString() }},
		{"old_plan", func(d *contract.Document, _ *contract.ReproductionAttempt) { d.Task.PlanVersion++ }},
		{"foreign_owner", func(_ *contract.Document, r *contract.ReproductionAttempt) { r.Owner.DelegationID = uuid.NewString() }},
		{"finished_delegation", func(d *contract.Document, r *contract.ReproductionAttempt) {
			delegation := d.Delegations[r.Owner.DelegationID]
			delegation.Status = "completed"
			d.Delegations[delegation.ID] = delegation
		}},
		{"wrong_role", func(d *contract.Document, r *contract.ReproductionAttempt) {
			d.Delegations[r.Owner.DelegationID].Execution.RoleID = "recon"
		}},
		{"finished_step", func(d *contract.Document, r *contract.ReproductionAttempt) {
			step := d.Steps[r.Owner.StepID]
			step.Status = "completed"
			d.Steps[step.ID] = step
		}},
		{"wrong_run", func(d *contract.Document, _ *contract.ReproductionAttempt) {
			for id, resource := range d.Resources {
				resource.RunID = uuid.NewString()
				d.Resources[id] = resource
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f, ledger, budget, record := claimedAttemptTraffic(t)
			f.store.mu.Lock()
			view := f.store.docs[f.id]
			test.change(&view.Document, record)
			f.store.docs[f.id] = view
			f.store.mu.Unlock()
			ledger.mu.Lock()
			ledger.records[record.ID] = copyJSON(*record)
			ledger.mu.Unlock()
			ctx, release, err := f.service.BindReproductionTraffic(context.Background(), f.id, record.ID, record.ClaimID, nil)
			if release != nil {
				release()
			}
			if err == nil || ctx != nil || len(budget.requests) != 0 {
				t.Fatal("unowned attempt received admission", err, budget.requests)
			}
		})
	}
	t.Run("exact_claim", func(t *testing.T) {
		f, _, budget, record := claimedAttemptTraffic(t)
		for _, claim := range []string{"", uuid.NewString()} {
			ctx, release, err := f.service.BindReproductionTraffic(context.Background(), f.id, record.ID, claim, nil)
			if release != nil {
				release()
			}
			if err == nil || ctx != nil {
				t.Fatal("wrong claim received admission", claim, err)
			}
		}
		ctx, release, err := f.service.BindReproductionTraffic(context.Background(), uuid.NewString(), record.ID, record.ClaimID, nil)
		if release != nil {
			release()
		}
		if err == nil || ctx != nil || len(budget.requests) != 0 {
			t.Fatal("foreign task received admission", err)
		}
	})
}

func TestAttemptTrafficFreezesScopeAndRechecksCurrentToolApproval(t *testing.T) {
	f, _, budget, record := claimedAttemptTraffic(t)
	ctx, guard, _ := bindAttemptTraffic(t, f, record)
	if err := guard.Check(ctx, attemptTrafficRequest(t, "GET", "/api/a")); err != nil {
		t.Fatal(err)
	}
	for _, req := range []*http.Request{attemptTrafficRequest(t, "GET", "/api/private/a"), attemptTrafficRequest(t, "POST", "/api/a")} {
		if err := guard.Check(ctx, req); !errors.Is(err, contract.ErrPermission) {
			t.Fatal("frozen request permission bypassed", err)
		}
	}
	approve := func(key, raw string) {
		t.Helper()
		ref := addPolicy(t, f, raw)
		if _, err := f.service.ApproveConstraints(context.Background(), ApproveConstraintsRequest{Command: f.cmd(key), ConstraintsRef: ref, Limits: contract.DefaultLimits()}); err != nil {
			t.Fatal(err)
		}
	}
	approve("attempt-traffic/expand", strings.Replace(attemptTrafficPolicy, `"/api"`, `"/"`, 1))
	if err := guard.Check(ctx, attemptTrafficRequest(t, "GET", "/outside")); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("approval expanded an existing attempt", err)
	}
	approve("attempt-traffic/narrow", strings.Replace(attemptTrafficPolicy, `"/api"`, `"/api/allowed"`, 1))
	if _, err := guard.Admit(ctx, attemptTrafficRequest(t, "GET", "/api/a")); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("current narrowed permission bypassed", err)
	}
	settle, err := guard.Admit(ctx, attemptTrafficRequest(t, "GET", "/api/allowed"))
	if err != nil {
		t.Fatal(err)
	}
	settle()
	settle()
	if len(budget.requests) != 1 || budget.requests[0].ClaimID != record.ClaimID || len(budget.settlements) != 1 || !budget.settlements[0].Attempted {
		t.Fatal("exact claim or conservative single settlement lost", budget.requests, budget.settlements)
	}
	approve("attempt-traffic/revoke-tool", strings.Replace(attemptTrafficPolicy, `["reproduce_finding"]`, `[]`, 1))
	if _, err := guard.Admit(ctx, attemptTrafficRequest(t, "GET", "/api/allowed")); !errors.Is(err, contract.ErrPermission) || len(budget.requests) != 1 {
		t.Fatal("revoked tool admitted a send", err, budget.requests)
	}
}

func TestAttemptTrafficBindingRequiresBothFrozenAndCurrentToolPermission(t *testing.T) {
	for _, frozenDenied := range []bool{false, true} {
		t.Run(map[bool]string{false: "current_denied", true: "frozen_denied"}[frozenDenied], func(t *testing.T) {
			denied := strings.Replace(attemptTrafficPolicy, `["reproduce_finding"]`, `[]`, 1)
			raw := attemptTrafficPolicy
			if frozenDenied {
				raw = denied
			}
			f, _, budget, req := attemptTrafficFoundationPolicy(t, raw)
			record, err := f.service.ReserveReproductionAttempt(context.Background(), req)
			if err != nil {
				t.Fatal(err)
			}
			record, err = f.service.ClaimReproductionAttempt(context.Background(), AttemptRequest{Command: f.cmd("attempt-traffic/claim"), AttemptID: record.ID})
			if err != nil {
				t.Fatal(err)
			}
			current := denied
			if frozenDenied {
				current = attemptTrafficPolicy
			}
			ref := addPolicy(t, f, current)
			if _, err := f.service.ApproveConstraints(context.Background(), ApproveConstraintsRequest{Command: f.cmd("attempt-traffic/before-bind-approval"), ConstraintsRef: ref, Limits: contract.DefaultLimits()}); err != nil {
				t.Fatal(err)
			}
			ctx, release, err := f.service.BindReproductionTraffic(context.Background(), f.id, record.ID, record.ClaimID, nil)
			if release != nil {
				release()
			}
			if !errors.Is(err, contract.ErrPermission) || ctx != nil || len(budget.requests) != 0 {
				t.Fatal("binding ignored frozen/current tool permission", err)
			}
		})
	}
}

func TestAttemptTrafficUsesSameLaneAndBudgetAsOwnedRun(t *testing.T) {
	f, _, budget, record := claimedAttemptTraffic(t)
	actionID, resourceID := uuid.NewString(), uuid.NewString()
	f.store.mu.Lock()
	view := f.store.docs[f.id]
	view.Document.Actions[actionID] = contract.Action{ID: actionID, StepID: f.steps[0].ID, Kind: "campaign_start", Status: "running"}
	view.Document.Resources[resourceID] = contract.Resource{ID: resourceID, ActionID: actionID, Kind: "run", ResourceID: record.Source.CampaignID, RunID: record.Source.OccurrenceRunID, Status: "active"}
	view.Document.Task.Limits.Concurrency = 1
	f.store.docs[f.id] = view
	f.store.mu.Unlock()
	runCtx, err := f.service.BindTraffic(context.Background(), f.id, resourceID, nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx, guard, _ := bindAttemptTraffic(t, f, record)
	run := traffic.HTTPGuardFromContext(runCtx)
	if run.Lane != guard.Lane {
		t.Fatal("attempt received an independent concurrency/rate lane")
	}
	release, err := run.Lane.Enter(runCtx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	wait, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if second, err := guard.Lane.Enter(wait); err == nil {
		second()
		t.Fatal("attempt bypassed occupied task concurrency")
	}
	release()
	for _, bound := range []struct {
		ctx   context.Context
		guard *traffic.HTTPGuard
	}{{runCtx, run}, {ctx, guard}} {
		settle, err := bound.guard.Admit(bound.ctx, attemptTrafficRequest(t, "GET", "/api/a"))
		if err != nil {
			t.Fatal(err)
		}
		settle()
	}
	if len(budget.requests) != 2 || budget.requests[0].TaskID != budget.requests[1].TaskID || budget.requests[0].ResourceID == budget.requests[1].ResourceID || budget.requests[0].ClaimID != "" || budget.requests[1].ClaimID != record.ClaimID {
		t.Fatal("run and attempt lost common accounting or exact owner", budget.requests)
	}
}

func TestAttemptTrafficObserverCancellationDoesNotCancelAcceptedWork(t *testing.T) {
	f, ledger, _, record := claimedAttemptTraffic(t)
	observer, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctx, release, err := f.service.BindReproductionTraffic(observer, f.id, record.ID, record.ClaimID, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	cancel()
	if ctx.Err() != nil || traffic.HTTPGuardFromContext(ctx).Context.Err() != nil {
		t.Fatal("observer owned accepted attempt cancellation")
	}
	ledger.mu.Lock()
	ledger.loseAcknowledgment = true
	ledger.mu.Unlock()
	_, err = f.service.CancelReproductionAttempt(context.Background(), AttemptRequest{Command: f.cmd("attempt-traffic/cancel-lost-ack"), AttemptID: record.ID})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("cancellation lost acknowledgement was not exercised", err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("committed cancellation with lost acknowledgement left work alive")
	}
	saved, err := ledger.GetAttempt(context.Background(), f.id, record.ID)
	if err != nil || !saved.CancelRequested || saved.State != contract.AttemptRunning {
		t.Fatal("cancellation manufactured execution completion", saved, err)
	}
}

type attemptTrafficLostCancelRead struct {
	contract.AttemptStore
	unavailable atomic.Bool
}

func (m *attemptTrafficLostCancelRead) SaveAttempt(ctx context.Context, write contract.AttemptWrite) (contract.Receipt, error) {
	receipt, err := m.AttemptStore.SaveAttempt(ctx, write)
	if err != nil {
		m.unavailable.Store(true)
	}
	return receipt, err
}

func (m *attemptTrafficLostCancelRead) GetAttempt(ctx context.Context, taskID, attemptID string) (*contract.ReproductionAttempt, error) {
	if m.unavailable.Load() {
		return nil, errors.New("attempt observation unavailable")
	}
	return m.AttemptStore.GetAttempt(ctx, taskID, attemptID)
}

func TestAttemptTrafficUnobservableCancellationFailsClosedLocally(t *testing.T) {
	f, ledger, _, record := claimedAttemptTraffic(t)
	_, guard, release := bindAttemptTraffic(t, f, record)
	f.service.attempts = &attemptTrafficLostCancelRead{AttemptStore: ledger}
	ledger.mu.Lock()
	ledger.loseAcknowledgment = true
	ledger.mu.Unlock()
	_, err := f.service.CancelReproductionAttempt(context.Background(), AttemptRequest{Command: f.cmd("attempt-traffic/unobservable-cancel"), AttemptID: record.ID})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("lost cancellation acknowledgement was not exercised", err)
	}
	if guard.Context.Err() == nil {
		t.Fatal("failed cancellation observation retained active local I/O")
	}
	if !f.service.attemptTrafficActive(f.id) {
		t.Fatal("unobservable cancellation pretended the owner had exited")
	}
	saved, err := ledger.GetAttempt(context.Background(), f.id, record.ID)
	if err != nil || !saved.CancelRequested || saved.State != contract.AttemptRunning {
		t.Fatal("unobservable cancellation manufactured terminal history", saved, err)
	}
	release()
	if f.service.attemptTrafficActive(f.id) {
		t.Fatal("owner release did not finish local drain")
	}
}

type attemptTrafficUnknownCancelWrite struct{ contract.AttemptStore }

func (m *attemptTrafficUnknownCancelWrite) SaveAttempt(context.Context, contract.AttemptWrite) (contract.Receipt, error) {
	return contract.Receipt{}, context.DeadlineExceeded
}

func TestAttemptTrafficUnacknowledgedCancellationFencesEvenWhenOldRecordIsVisible(t *testing.T) {
	for _, alreadyBound := range []bool{false, true} {
		t.Run(map[bool]string{false: "before_binding", true: "active_binding"}[alreadyBound], func(t *testing.T) {
			f, ledger, _, record := claimedAttemptTraffic(t)
			var owned context.Context
			if alreadyBound {
				var release func()
				owned, _, release = bindAttemptTraffic(t, f, record)
				defer release()
			}
			f.service.attempts = &attemptTrafficUnknownCancelWrite{AttemptStore: ledger}
			_, err := f.service.CancelReproductionAttempt(context.Background(), AttemptRequest{Command: f.cmd("attempt-traffic/cancel-write-unknown"), AttemptID: record.ID})
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("unknown write outcome was not exercised", err)
			}
			if owned != nil && owned.Err() == nil {
				t.Fatal("visible old record overrode authorized local cancellation")
			}
			saved, err := ledger.GetAttempt(context.Background(), f.id, record.ID)
			if err != nil || saved.State != contract.AttemptRunning || saved.CancelRequested {
				t.Fatal("fixture did not retain the old unresolved record", saved, err)
			}
			next, release, err := f.service.BindReproductionTraffic(context.Background(), f.id, record.ID, record.ClaimID, nil)
			if release != nil {
				release()
			}
			if !errors.Is(err, contract.ErrConflict) || next != nil {
				t.Fatal("old record resurrected locally cancelled admission", err)
			}
		})
	}
}

type attemptTrafficReadGate struct {
	contract.AttemptStore
	read             atomic.Int64
	gateAt           int64
	entered, proceed chan struct{}
}

func (g *attemptTrafficReadGate) GetAttempt(ctx context.Context, taskID, id string) (*contract.ReproductionAttempt, error) {
	record, err := g.AttemptStore.GetAttempt(ctx, taskID, id)
	if g.read.Add(1) == g.gateAt {
		close(g.entered)
		select {
		case <-g.proceed:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return record, err
}

func TestAttemptTrafficConcurrentCancellationCannotEscapeBinding(t *testing.T) {
	for _, at := range []int64{2, 3} {
		t.Run(map[int64]string{2: "before_registration", 3: "after_registration"}[at], func(t *testing.T) {
			f, ledger, _, record := claimedAttemptTraffic(t)
			gate := &attemptTrafficReadGate{AttemptStore: ledger, gateAt: at, entered: make(chan struct{}), proceed: make(chan struct{})}
			f.service.attempts = gate
			result := make(chan error, 1)
			go func() {
				ctx, release, err := f.service.BindReproductionTraffic(context.Background(), f.id, record.ID, record.ClaimID, nil)
				if release != nil {
					release()
				}
				if err == nil || ctx != nil {
					result <- errors.New("cancelled attempt received a live binding")
					return
				}
				result <- nil
			}()
			select {
			case <-gate.entered:
			case <-time.After(time.Second):
				t.Fatal("binding did not reach controlled race boundary")
			}
			if _, err := f.service.CancelReproductionAttempt(context.Background(), AttemptRequest{Command: f.cmd("attempt-traffic/racing-cancel"), AttemptID: record.ID}); err != nil {
				close(gate.proceed)
				t.Fatal(err)
			}
			close(gate.proceed)
			select {
			case err := <-result:
				if err != nil {
					t.Fatal(err)
				}
			case <-time.After(time.Second):
				t.Fatal("binding did not reject concurrent cancellation")
			}
		})
	}
}

func TestAttemptTrafficClaimRemainsSpentAfterRelease(t *testing.T) {
	f, _, budget, record := claimedAttemptTraffic(t)
	ctx, guard, release := bindAttemptTraffic(t, f, record)
	assertDenied := func() {
		t.Helper()
		next, done, err := f.service.BindReproductionTraffic(context.Background(), f.id, record.ID, record.ClaimID, nil)
		if done != nil {
			done()
		}
		if !errors.Is(err, contract.ErrConflict) || next != nil {
			t.Fatal("same durable claim acquired another execution binding", err)
		}
	}
	assertDenied()
	release()
	release()
	assertDenied()
	if ctx.Err() == nil || guard.Context.Err() == nil {
		t.Fatal("release retained a live execution context")
	}
	if _, err := guard.Admit(context.Background(), attemptTrafficRequest(t, "GET", "/api/a")); err == nil || len(budget.requests) != 0 {
		t.Fatal("released binding could send again", err)
	}
}

func TestAttemptTrafficShutdownAndFinalizationWaitForRelease(t *testing.T) {
	t.Run("shutdown", func(t *testing.T) {
		f, _, _, record := claimedAttemptTraffic(t)
		ctx, _, release := bindAttemptTraffic(t, f, record)
		f.service.BeginShutdown()
		if ctx.Err() == nil {
			t.Fatal("shutdown left accepted attempt alive")
		}
		wait, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		defer cancel()
		if err := f.service.Close(wait); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("shutdown declared drain before binding owner exited", err)
		}
		release()
		if err := f.service.Close(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("finalize", func(t *testing.T) {
		f, _, _, record := claimedAttemptTraffic(t)
		_, _, release := bindAttemptTraffic(t, f, record)
		_, err := f.service.CompleteReproductionAttempt(context.Background(), CompleteAttemptRequest{AttemptRequest: AttemptRequest{Command: f.cmd("attempt-traffic/complete"), AttemptID: record.ID}, ClaimID: record.ClaimID, State: contract.AttemptCancelled, Result: contract.AttemptResult{Verdict: "unknown", CompletionReason: "cancelled", Runs: record.Runs}})
		if err != nil {
			t.Fatal(err)
		}
		f.store.mu.Lock()
		view := f.store.docs[f.id]
		for id, delegation := range view.Document.Delegations {
			delegation.Status = "completed"
			view.Document.Delegations[id] = delegation
		}
		f.store.docs[f.id] = view
		f.store.mu.Unlock()
		if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("attempt-traffic/early-finalize"), State: contract.Partial}); !errors.Is(err, contract.ErrConflict) {
			t.Fatal("terminal metadata hid a still-held execution binding", err)
		}
		release()
		if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("attempt-traffic/finalize"), State: contract.Partial}); err != nil {
			t.Fatal("released terminal attempt prevented finalization", err)
		}
	})
}

func TestAttemptTrafficTerminalRecordAndOwnerReleaseReapBindingInEitherOrder(t *testing.T) {
	for _, completeFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "release_first", true: "complete_first"}[completeFirst], func(t *testing.T) {
			f, ledger, _, record := claimedAttemptTraffic(t)
			_, _, release := bindAttemptTraffic(t, f, record)
			complete := func() {
				t.Helper()
				_, err := f.service.CompleteReproductionAttempt(context.Background(), CompleteAttemptRequest{AttemptRequest: AttemptRequest{Command: f.cmd("attempt-traffic/complete-reap"), AttemptID: record.ID}, ClaimID: record.ClaimID, State: contract.AttemptCancelled, Result: contract.AttemptResult{Verdict: "unknown", CompletionReason: "cancelled", Runs: record.Runs}})
				if err != nil {
					t.Fatal(err)
				}
			}
			bindingExists := func() bool {
				f.service.mu.Lock()
				defer f.service.mu.Unlock()
				return f.service.attemptTraffic[f.id+"/"+record.ID] != nil
			}
			if completeFirst {
				complete()
			} else {
				release()
			}
			if !bindingExists() {
				t.Fatal("binding fence was removed before both terminal confirmation and owner exit")
			}
			if completeFirst {
				release()
			} else {
				complete()
			}
			if bindingExists() {
				t.Fatal("fully settled binding leaked its registry slot")
			}
			saved, err := ledger.GetAttempt(context.Background(), f.id, record.ID)
			if err != nil || !saved.State.Terminal() {
				t.Fatal("local reaping changed durable history", saved, err)
			}
			if next, done, err := f.service.BindReproductionTraffic(context.Background(), f.id, record.ID, record.ClaimID, nil); err == nil {
				if done != nil {
					done()
				}
				t.Fatal("terminal history allowed a reaped claim to restart", next)
			}
		})
	}
}

func TestAttemptTrafficDelayedCancellationObservationCannotEraseTerminalConfirmation(t *testing.T) {
	f, _, _, record := claimedAttemptTraffic(t)
	_, _, release := bindAttemptTraffic(t, f, record)
	stale := copyJSON(*record)
	stale.CancelRequested = true
	_, err := f.service.CompleteReproductionAttempt(context.Background(), CompleteAttemptRequest{AttemptRequest: AttemptRequest{Command: f.cmd("attempt-traffic/terminal-before-old-observation"), AttemptID: record.ID}, ClaimID: record.ClaimID, State: contract.AttemptCancelled, Result: contract.AttemptResult{Verdict: "unknown", CompletionReason: "cancelled", Runs: record.Runs}})
	if err != nil {
		t.Fatal(err)
	}
	// An earlier cancellation read may return after a newer terminal write.
	f.service.syncAttemptTraffic(context.Background(), f.id, record.ID, &stale)
	release()
	f.service.mu.Lock()
	retained := f.service.attemptTraffic[f.id+"/"+record.ID] != nil
	f.service.mu.Unlock()
	if retained {
		t.Fatal("delayed old observation erased terminal confirmation and leaked the binding")
	}
}

func TestAttemptTrafficCompletionBeforeRegistrationDoesNotLeakSpentBinding(t *testing.T) {
	f, ledger, _, record := claimedAttemptTraffic(t)
	gate := &attemptTrafficReadGate{AttemptStore: ledger, gateAt: 2, entered: make(chan struct{}), proceed: make(chan struct{})}
	f.service.attempts = gate
	result := make(chan error, 1)
	go func() {
		ctx, release, err := f.service.BindReproductionTraffic(context.Background(), f.id, record.ID, record.ClaimID, nil)
		if release != nil {
			release()
		}
		if err == nil || ctx != nil {
			result <- errors.New("already completed attempt received a binding")
			return
		}
		result <- nil
	}()
	select {
	case <-gate.entered:
	case <-time.After(time.Second):
		t.Fatal("binding did not reach pre-registration read")
	}
	_, err := f.service.CompleteReproductionAttempt(context.Background(), CompleteAttemptRequest{AttemptRequest: AttemptRequest{Command: f.cmd("attempt-traffic/complete-before-registration"), AttemptID: record.ID}, ClaimID: record.ClaimID, State: contract.AttemptCancelled, Result: contract.AttemptResult{Verdict: "unknown", CompletionReason: "cancelled", Runs: record.Runs}})
	close(gate.proceed)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("binding did not observe completed attempt")
	}
	f.service.mu.Lock()
	retained := f.service.attemptTraffic[f.id+"/"+record.ID] != nil
	f.service.mu.Unlock()
	if retained {
		t.Fatal("failed binding retained a tombstone for confirmed terminal work")
	}
}

func TestAttemptTrafficStopCancelsBeforeBlockedJournalCompletes(t *testing.T) {
	f, _, _, record := claimedAttemptTraffic(t)
	ctx, guard, release := bindAttemptTraffic(t, f, record)
	entered := make(chan struct{})
	var once sync.Once
	f.store.saveHook = func(ctx context.Context) error {
		once.Do(func() { close(entered) })
		<-ctx.Done()
		return ctx.Err()
	}
	t.Cleanup(func() { f.store.saveHook = nil })
	command := f.cmd("attempt-traffic/stop-blocked-journal")
	type stopped struct {
		result StopResult
		err    error
	}
	done := make(chan stopped, 1)
	go func() { result, err := f.service.Stop(context.Background(), command); done <- stopped{result, err} }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("Stop did not reach the blocked journal")
	}
	if ctx.Err() == nil || guard.Context.Err() == nil {
		t.Fatal("journal blocked cancellation of admitted work")
	}
	if _, err := guard.Admit(context.Background(), attemptTrafficRequest(t, "GET", "/api/a")); err == nil {
		t.Fatal("Stop latch allowed another send")
	}
	select {
	case got := <-done:
		if got.err != nil || !got.result.Accepted || got.result.Journaled {
			t.Fatal("Stop acceptance depended on journal availability", got)
		}
	case <-time.After(time.Second):
		t.Fatal("blocked journal held Stop indefinitely")
	}
	release()
	if next, nextRelease, err := f.service.BindReproductionTraffic(context.Background(), f.id, record.ID, record.ClaimID, nil); err == nil {
		if nextRelease != nil {
			nextRelease()
		}
		t.Fatal("stopped task recreated admission", next)
	}
}

type attemptTrafficUnknownStopStore struct{ contract.Store }

func (s *attemptTrafficUnknownStopStore) RequestStop(context.Context, string) error {
	return context.DeadlineExceeded
}

func TestAttemptTrafficUnacknowledgedStopFencesWithoutClaimingDurableAcceptance(t *testing.T) {
	f, _, budget, record := claimedAttemptTraffic(t)
	ctx, guard, _ := bindAttemptTraffic(t, f, record)
	f.service.store = &attemptTrafficUnknownStopStore{Store: f.store}
	result, err := f.service.Stop(context.Background(), f.cmd("attempt-traffic/stop-write-unknown"))
	if !errors.Is(err, context.DeadlineExceeded) || result.Accepted || result.Journaled {
		t.Fatal("unconfirmed Stop was reported as durably accepted", result, err)
	}
	if ctx.Err() == nil || guard.Context.Err() == nil {
		t.Fatal("unknown Stop write left local I/O alive")
	}
	view, err := f.store.Get(context.Background(), f.id)
	if err != nil || view.StopRequested || view.Document.Task.State != contract.Running {
		t.Fatal("fixture did not retain the old task/latch", view, err)
	}
	if _, err := f.service.TaskContext(context.Background(), f.id); !errors.Is(err, contract.ErrInterrupted) {
		t.Fatal("visible old latch resurrected a task context", err)
	}
	if _, err := guard.Admit(context.Background(), attemptTrafficRequest(t, "GET", "/api/a")); err == nil || len(budget.requests) != 0 {
		t.Fatal("unknown Stop outcome allowed another send", err)
	}
}

type attemptTrafficFailingSettlement struct{ *admissionStore }

func (b *attemptTrafficFailingSettlement) SettleBudget(context.Context, contract.BudgetSettlement) (contract.BudgetPermit, error) {
	return contract.BudgetPermit{}, errors.New("settlement unavailable")
}

func TestAttemptTrafficFailedSettlementFencesFurtherTaskWork(t *testing.T) {
	f, _, budget, record := claimedAttemptTraffic(t)
	f.service.budgets = &attemptTrafficFailingSettlement{budget}
	ctx, guard, _ := bindAttemptTraffic(t, f, record)
	settle, err := guard.Admit(ctx, attemptTrafficRequest(t, "GET", "/api/a"))
	if err != nil {
		t.Fatal(err)
	}
	settle()
	settle()
	if ctx.Err() == nil {
		t.Fatal("failed accounting left current execution alive")
	}
	if _, err := f.service.TaskContext(context.Background(), f.id); !errors.Is(err, contract.ErrInterrupted) {
		t.Fatal("unresolved settlement allowed a replacement root", err)
	}
	if _, err := guard.Admit(context.Background(), attemptTrafficRequest(t, "GET", "/api/a")); err == nil || len(budget.requests) != 1 {
		t.Fatal("unresolved settlement admitted another request", err, budget.requests)
	}
	if _, err := f.service.AcceptAction(context.Background(), AcceptActionRequest{Command: f.cmd("attempt-traffic/after-uncertain-settlement"), StepID: record.Owner.StepID, Kind: "reproduce"}); !errors.Is(err, contract.ErrInterrupted) {
		t.Fatal("unresolved settlement allowed new task work", err)
	}
}

type attemptTrafficLostBudgetAcknowledgment struct {
	*admissionStore
	alreadyAcknowledged bool
}

func (b *attemptTrafficLostBudgetAcknowledgment) ReserveBudget(ctx context.Context, req contract.BudgetRequest) (contract.BudgetPermit, error) {
	permit, err := b.admissionStore.ReserveBudget(ctx, req)
	if err != nil {
		return permit, err
	}
	if b.alreadyAcknowledged {
		permit.Fresh = false
		return permit, nil
	}
	return contract.BudgetPermit{}, context.DeadlineExceeded
}

func TestAttemptTrafficUnknownBudgetReservationCannotAuthorizeRetry(t *testing.T) {
	for _, replayed := range []bool{false, true} {
		t.Run(map[bool]string{false: "lost_acknowledgment", true: "not_fresh"}[replayed], func(t *testing.T) {
			f, _, budget, record := claimedAttemptTraffic(t)
			f.service.budgets = &attemptTrafficLostBudgetAcknowledgment{admissionStore: budget, alreadyAcknowledged: replayed}
			ctx, guard, _ := bindAttemptTraffic(t, f, record)
			release, err := guard.Admit(ctx, attemptTrafficRequest(t, "GET", "/api/a"))
			if release != nil {
				release()
			}
			want := error(context.DeadlineExceeded)
			if replayed {
				want = contract.ErrConflict
			}
			if !errors.Is(err, want) || len(budget.requests) != 1 || len(budget.settlements) != 0 {
				t.Fatal("uncertain reservation was released or authorized transport", err, budget.requests, budget.settlements)
			}
			if ctx.Err() == nil || guard.Context.Err() == nil {
				t.Fatal("unknown reservation left an active execution context")
			}
			if _, err := f.service.TaskContext(context.Background(), f.id); !errors.Is(err, contract.ErrInterrupted) {
				t.Fatal("unknown reservation allowed a replacement task root", err)
			}
			if _, err := guard.Admit(context.Background(), attemptTrafficRequest(t, "GET", "/api/a")); err == nil || len(budget.requests) != 1 {
				t.Fatal("unknown reservation triggered a new charge/send identity", err, budget.requests)
			}
		})
	}
}
