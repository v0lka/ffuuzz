package autopilot

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/traffic"
	"github.com/google/uuid"
)

const fixturePolicy = `{"schema_version":1,"targets":[{"origin":"http://fixture.test","allow_paths":["/api"],"exclude_paths":["/api/private"],"methods":["GET"]}],"credentials":[],"tools":{"recon":["inspect_inputs"]},"redirects":"none"}`

type admissionStore struct {
	mu          sync.Mutex
	requests    []contract.BudgetRequest
	settlements []contract.BudgetSettlement
	deny        error
	exhausted   bool
}

func (b *admissionStore) ReserveBudget(_ context.Context, r contract.BudgetRequest) (contract.BudgetPermit, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.deny != nil {
		return contract.BudgetPermit{}, b.deny
	}
	b.requests = append(b.requests, r)
	return contract.BudgetPermit{ID: r.ID, TaskID: r.TaskID, Epoch: r.Epoch, Kind: r.Kind, Fresh: true}, nil
}
func (b *admissionStore) SettleBudget(_ context.Context, r contract.BudgetSettlement) (contract.BudgetPermit, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.settlements = append(b.settlements, r)
	return contract.BudgetPermit{}, nil
}
func (b *admissionStore) GetBudget(context.Context, string) (contract.BudgetView, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return contract.BudgetView{Exhausted: b.exhausted}, nil
}

func addPolicy(t *testing.T, f fixture, raw string) string {
	t.Helper()
	id := uuid.NewString()
	if err := f.service.PutSnapshot(context.Background(), contract.Snapshot{ID: id, TaskID: f.id, Kind: "constraints", Content: []byte(raw), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestPlannerProposalDoesNotApproveAuthority(t *testing.T) {
	f := foundation(t, true, 1)
	wide := addPolicy(t, f, strings.Replace(fixturePolicy, `"/api"`, `"/"`, 1))
	if _, err := f.service.PutPlan(context.Background(), PutPlanRequest{Command: f.cmd("proposal"), Plan: contract.Plan{Version: 2, ConstraintsRef: wide, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	v, _ := f.service.Get(context.Background(), f.id)
	if v.Document.Task.ApprovedConstraintsRef != f.constraints || v.Document.Task.ConstraintsRef != wide {
		t.Fatal("proposal changed authority")
	}
	delegation, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("delegate"), PlanVersion: 2, StepID: f.steps[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.service.AuthorizeTool(context.Background(), f.id, delegation.EntityID, "inspect_inputs"); err != nil {
		t.Fatal(err)
	}
	if err = f.service.AuthorizeTool(context.Background(), f.id, delegation.EntityID, "start_campaign"); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("role expanded", err)
	}
	denied := addPolicy(t, f, strings.Replace(fixturePolicy, `["inspect_inputs"]`, `[]`, 1))
	if _, err = f.service.ApproveConstraints(context.Background(), ApproveConstraintsRequest{Command: f.cmd("narrow"), ConstraintsRef: denied, Limits: contract.DefaultLimits()}); err != nil {
		t.Fatal(err)
	}
	if err = f.service.AuthorizeTool(context.Background(), f.id, delegation.EntityID, "inspect_inputs"); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("narrowing ignored", err)
	}
}

func ownedTraffic(t testing.TB, f fixture) string {
	t.Helper()
	d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("delegate"), PlanVersion: 1, StepID: f.steps[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	_ = d
	a, err := f.service.AcceptAction(context.Background(), AcceptActionRequest{Command: f.cmd("action"), StepID: f.steps[0].ID, Kind: "campaign_start"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := f.service.AttachResource(context.Background(), AttachResourceRequest{Command: f.cmd("resource"), ActionID: a.EntityID, Kind: "run", ResourceID: uuid.NewString(), RunID: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	return r.EntityID
}

func TestTrafficBindingFreezesScopeAndChecksCurrentApproval(t *testing.T) {
	f := foundation(t, true, 1)
	ledger := &admissionStore{}
	f.service.budgets = ledger
	resource := ownedTraffic(t, f)
	ctx, err := f.service.BindTraffic(context.Background(), f.id, resource, nil)
	if err != nil {
		t.Fatal(err)
	}
	g := traffic.HTTPGuardFromContext(ctx)
	request := func(path string) *http.Request {
		r, e := http.NewRequest("GET", "http://fixture.test"+path, nil)
		if e != nil {
			t.Fatal(e)
		}
		return r
	}
	if err = g.Check(ctx, request("/api/a")); err != nil {
		t.Fatal(err)
	}
	if err = g.Check(ctx, request("/api/private/a")); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("exclusion bypass", err)
	}
	wide := addPolicy(t, f, strings.Replace(fixturePolicy, `"/api"`, `"/"`, 1))
	if _, err = f.service.ApproveConstraints(ctx, ApproveConstraintsRequest{Command: f.cmd("expand"), ConstraintsRef: wide, Limits: contract.DefaultLimits()}); err != nil {
		t.Fatal(err)
	}
	if err = g.Check(ctx, request("/outside")); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("existing run expanded", err)
	}
	narrow := addPolicy(t, f, strings.Replace(fixturePolicy, `"/api"`, `"/api/allowed"`, 1))
	if _, err = f.service.ApproveConstraints(ctx, ApproveConstraintsRequest{Command: f.cmd("narrow"), ConstraintsRef: narrow, Limits: contract.DefaultLimits()}); err != nil {
		t.Fatal(err)
	}
	if _, err = g.Admit(ctx, request("/api/a")); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("narrowing bypass", err)
	}
	release, err := g.Admit(ctx, request("/api/allowed"))
	if err != nil {
		t.Fatal(err)
	}
	release()
	release()
	if len(ledger.requests) != 1 || len(ledger.settlements) != 1 || !ledger.settlements[0].Attempted {
		t.Fatal("attempt accounting", ledger)
	}
	if _, err = f.service.Stop(ctx, f.cmd("stop")); err != nil {
		t.Fatal(err)
	}
	if _, err = g.Admit(ctx, request("/api/allowed")); err == nil {
		t.Fatal("send after Stop")
	}
}

func TestInferenceSlotReleasedOnCompletionAndStopCancelsQueue(t *testing.T) {
	f := foundation(t, true, 1)
	ledger := &admissionStore{}
	f.service.budgets = ledger
	req := ModelRequest{TaskID: f.id, BackendID: "local", InputTokens: 20, OutputTokens: 30}
	first, err := f.service.AdmitModel(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	queued := make(chan error, 1)
	go func() { _, err := f.service.AdmitModel(context.Background(), req); queued <- err }()
	select {
	case err := <-queued:
		t.Fatal("second inference admitted", err)
	case <-time.After(20 * time.Millisecond):
	}
	if _, err = f.service.Stop(context.Background(), f.cmd("stop")); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-queued:
		if err == nil {
			t.Fatal("queue survived Stop")
		}
	case <-time.After(time.Second):
		t.Fatal("queue did not cancel")
	}
	if err = first.Complete(ModelUsage{InputTokens: 20, OutputTokens: 30, Attempted: true, Estimated: true}); err != nil {
		t.Fatal(err)
	}
	if err = first.Complete(ModelUsage{}); err != nil {
		t.Fatal(err)
	}
	if len(ledger.requests) != 1 || len(ledger.settlements) != 1 {
		t.Fatal("double completion", ledger)
	}
}

func TestOldApprovalRetryKeepsLatestLaneLimits(t *testing.T) {
	f := foundation(t, true, 1)
	f.service.budgets = &admissionStore{}
	ctx, err := f.service.BindTraffic(context.Background(), f.id, ownedTraffic(t, f), nil)
	if err != nil {
		t.Fatal(err)
	}
	limits := contract.DefaultLimits()
	limits.Concurrency = 3
	old := ApproveConstraintsRequest{Command: f.cmd("old-approval"), ConstraintsRef: f.constraints, Limits: limits}
	if _, err = f.service.ApproveConstraints(ctx, old); err != nil {
		t.Fatal(err)
	}
	limits.Concurrency = 1
	if _, err = f.service.ApproveConstraints(ctx, ApproveConstraintsRequest{Command: f.cmd("new-approval"), ConstraintsRef: f.constraints, Limits: limits}); err != nil {
		t.Fatal(err)
	}
	if _, err = f.service.ApproveConstraints(ctx, old); err != nil {
		t.Fatal(err)
	}
	lane := traffic.HTTPGuardFromContext(ctx).Lane
	release, err := lane.Enter(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	wait, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if second, err := lane.Enter(wait); err == nil {
		second()
		t.Fatal("old receipt restored concurrency")
	}
}

func TestBudgetHaltCancelsExistingWorkAndBlocksNewRoots(t *testing.T) {
	f := foundation(t, true, 1)
	ledger := &admissionStore{}
	f.service.budgets = ledger
	ctx, err := f.service.BindTraffic(context.Background(), f.id, ownedTraffic(t, f), nil)
	if err != nil {
		t.Fatal(err)
	}
	guard := traffic.HTTPGuardFromContext(ctx)
	ledger.mu.Lock()
	ledger.deny = contract.ErrBudget
	ledger.exhausted = true
	ledger.mu.Unlock()
	req, _ := http.NewRequest("GET", "http://fixture.test/api", nil)
	if _, err = guard.Admit(ctx, req); !errors.Is(err, contract.ErrBudget) {
		t.Fatal(err)
	}
	if guard.Context.Err() == nil {
		t.Fatal("owned work not cancelled")
	}
	if _, err = f.service.TaskContext(ctx, f.id); !errors.Is(err, contract.ErrBudget) {
		t.Fatal("new root bypassed halt", err)
	}
	if _, err = f.service.AcceptAction(ctx, AcceptActionRequest{Command: f.cmd("after-halt"), StepID: f.steps[0].ID, Kind: "campaign_start"}); !errors.Is(err, contract.ErrBudget) {
		t.Fatal("new action after halt", err)
	}
}

func TestActiveReproductionBindingRemainsGated(t *testing.T) {
	f := foundation(t, true, 1)
	f.service.budgets = &admissionStore{}
	_, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("delegate"), PlanVersion: 1, StepID: f.steps[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	a, err := f.service.AcceptAction(context.Background(), AcceptActionRequest{Command: f.cmd("reproduce"), StepID: f.steps[0].ID, Kind: "reproduce"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := f.service.AttachResource(context.Background(), AttachResourceRequest{Command: f.cmd("attempt"), ActionID: a.EntityID, Kind: "reproduction", ResourceID: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.service.BindTraffic(context.Background(), f.id, r.EntityID, nil); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("active reproduction enabled before attempt history", err)
	}
}
