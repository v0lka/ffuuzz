package autopilot

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/traffic"
)

// Each callback runs at the reservation boundary, after the service observed
// the task. This makes a concurrent committed task change deterministic without
// relying on goroutine scheduling or repeating a real model/target operation.
type retryAdmissionStore struct {
	admissionStore
	calls []contract.BudgetRequest
	hook  func(context.Context, contract.BudgetRequest, int) (contract.BudgetPermit, error)
}

func (s *retryAdmissionStore) ReserveBudget(ctx context.Context, request contract.BudgetRequest) (contract.BudgetPermit, error) {
	s.mu.Lock()
	s.calls = append(s.calls, request)
	call := len(s.calls)
	s.mu.Unlock()
	if s.hook != nil {
		return s.hook(ctx, request, call)
	}
	return s.admissionStore.ReserveBudget(ctx, request)
}

func retryAdmissionRevision(f fixture, approval string) {
	f.store.mu.Lock()
	defer f.store.mu.Unlock()
	view := f.store.docs[f.id]
	view.Document.Task.Revision++
	if approval != "" {
		view.Document.Task.ApprovedConstraintsRef = approval
	}
	f.store.docs[f.id] = view
}

func retryAdmissionSameIdentity(t *testing.T, requests []contract.BudgetRequest) {
	t.Helper()
	if len(requests) == 0 || requests[0].ID == "" {
		t.Fatal("no reservation identity was assigned")
	}
	for i, request := range requests {
		if request.ID != requests[0].ID || request.TaskID != requests[0].TaskID || request.Kind != requests[0].Kind || request.ResourceID != requests[0].ResourceID || request.ClaimID != requests[0].ClaimID || request.BackendID != requests[0].BackendID || request.InputTokens != requests[0].InputTokens || request.OutputTokens != requests[0].OutputTokens {
			t.Fatal("metadata retry changed execution identity", requests)
		}
		if i > 0 && request.TaskRevision <= requests[i-1].TaskRevision {
			t.Fatal("metadata retry did not refresh the observed revision", requests)
		}
	}
}

func TestAdmitModelRetriesConfirmedRevisionConflictsWithOneReservation(t *testing.T) {
	f := foundation(t, true, 1)
	approved := addPolicy(t, f, strings.Replace(fixturePolicy, `"/api"`, `"/api/allowed"`, 1))
	store := &retryAdmissionStore{}
	store.hook = func(ctx context.Context, request contract.BudgetRequest, call int) (contract.BudgetPermit, error) {
		if call < 3 {
			retryAdmissionRevision(f, approved)
			return contract.BudgetPermit{}, contract.ErrConflict
		}
		return store.admissionStore.ReserveBudget(ctx, request)
	}
	f.service.budgets = store
	lease, err := f.service.AdmitModel(context.Background(), ModelRequest{TaskID: f.id, BackendID: "local", InputTokens: 20, OutputTokens: 30})
	if err != nil {
		t.Fatal("a concurrent task commit aborted model admission", err)
	}
	if len(store.calls) != 3 || len(store.requests) != 1 || store.calls[0].PolicyRef != f.constraints || store.calls[1].PolicyRef != approved || store.calls[2].PolicyRef != approved {
		t.Fatal("admission did not re-read current task authority", store.calls, store.requests)
	}
	retryAdmissionSameIdentity(t, store.calls)
	if err := lease.Complete(ModelUsage{Attempted: true, InputTokens: 20, OutputTokens: 30}); err != nil {
		t.Fatal(err)
	}
	if err := lease.Complete(ModelUsage{}); err != nil {
		t.Fatal(err)
	}
	if len(store.settlements) != 1 || store.settlements[0].ID != store.calls[0].ID || !store.settlements[0].Attempted {
		t.Fatal("one admitted model effect did not settle exactly once", store.settlements)
	}
}

func TestAdmitModelRetriesAreBoundedAndDoNotRepeatUncertainReservations(t *testing.T) {
	for _, mode := range []string{"conflicts", "unknown_commit", "observed_permit"} {
		t.Run(mode, func(t *testing.T) {
			f := foundation(t, true, 1)
			store := &retryAdmissionStore{}
			store.hook = func(ctx context.Context, request contract.BudgetRequest, _ int) (contract.BudgetPermit, error) {
				switch mode {
				case "conflicts":
					retryAdmissionRevision(f, "")
					return contract.BudgetPermit{}, contract.ErrConflict
				case "unknown_commit":
					// The acknowledgement can be lost after this reservation was
					// charged; no additional identity may be admitted here.
					if _, err := store.admissionStore.ReserveBudget(ctx, request); err != nil {
						t.Fatal(err)
					}
					return contract.BudgetPermit{}, errors.New("PRIVATE lost reservation acknowledgement")
				default:
					return contract.BudgetPermit{ID: request.ID, TaskID: request.TaskID, Fresh: false}, nil
				}
			}
			f.service.budgets = store
			lease, err := f.service.AdmitModel(context.Background(), ModelRequest{TaskID: f.id, BackendID: "local", InputTokens: 20, OutputTokens: 30})
			if err == nil || lease != nil || strings.Contains(err.Error(), "PRIVATE") {
				t.Fatal("failed reservation granted or exposed a model effect", lease, err)
			}
			expected := 1
			if mode == "conflicts" {
				expected = 5
				if !errors.Is(err, contract.ErrConflict) {
					t.Fatal("bounded conflicts lost their failure category", err)
				}
			}
			if len(store.calls) != expected || len(store.settlements) != 0 {
				t.Fatal("failed reservation retried or settled outside its contract", store.calls, store.settlements)
			}
			retryAdmissionSameIdentity(t, store.calls)
			select {
			case f.service.inference <- struct{}{}:
				<-f.service.inference
			default:
				t.Fatal("failed admission retained the inference slot")
			}
		})
	}
}

func TestAdmitModelRechecksStopBeforeConflictRetry(t *testing.T) {
	f := foundation(t, true, 1)
	store := &retryAdmissionStore{}
	store.hook = func(context.Context, contract.BudgetRequest, int) (contract.BudgetPermit, error) {
		if _, err := f.service.Stop(context.Background(), f.cmd("stop-before-model-retry")); err != nil {
			t.Fatal(err)
		}
		return contract.BudgetPermit{}, contract.ErrConflict
	}
	f.service.budgets = store
	lease, err := f.service.AdmitModel(context.Background(), ModelRequest{TaskID: f.id, BackendID: "local", InputTokens: 20, OutputTokens: 30})
	if err == nil || lease != nil || len(store.calls) != 1 || len(store.requests) != 0 || len(store.settlements) != 0 {
		t.Fatal("Stop permitted a subsequent model reservation", lease, err, store.calls)
	}
}

func retryAdmissionTraffic(t *testing.T, f fixture, store *retryAdmissionStore) (context.Context, *traffic.HTTPGuard, *http.Request) {
	t.Helper()
	f.service.budgets = store
	ctx, err := f.service.BindTraffic(context.Background(), f.id, ownedTraffic(t, f), nil)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodGet, "http://fixture.test/api/a", nil)
	if err != nil {
		t.Fatal(err)
	}
	return ctx, traffic.HTTPGuardFromContext(ctx), request
}

func TestTrafficAdmissionRetriesConfirmedConflictsWithOneReservation(t *testing.T) {
	f := foundation(t, true, 1)
	store := &retryAdmissionStore{}
	store.hook = func(ctx context.Context, request contract.BudgetRequest, call int) (contract.BudgetPermit, error) {
		if call < 3 {
			retryAdmissionRevision(f, "")
			return contract.BudgetPermit{}, contract.ErrConflict
		}
		return store.admissionStore.ReserveBudget(ctx, request)
	}
	ctx, guard, request := retryAdmissionTraffic(t, f, store)
	release, err := guard.Admit(ctx, request)
	if err != nil {
		t.Fatal("concurrent task commits aborted target admission", err)
	}
	if len(store.calls) != 3 || len(store.requests) != 1 {
		t.Fatal("target metadata conflicts changed effect count", store.calls, store.requests)
	}
	retryAdmissionSameIdentity(t, store.calls)
	release()
	release()
	if len(store.settlements) != 1 || !store.settlements[0].Attempted || store.settlements[0].ID != store.calls[0].ID {
		t.Fatal("target reservation did not settle exactly once", store.settlements)
	}
}

func TestTrafficAdmissionConflictRetryRechecksCurrentScopeAndStop(t *testing.T) {
	for _, mode := range []string{"narrowed_scope", "stop"} {
		t.Run(mode, func(t *testing.T) {
			f := foundation(t, true, 1)
			approved := addPolicy(t, f, strings.Replace(fixturePolicy, `"/api"`, `"/api/allowed"`, 1))
			store := &retryAdmissionStore{}
			store.hook = func(context.Context, contract.BudgetRequest, int) (contract.BudgetPermit, error) {
				if mode == "narrowed_scope" {
					retryAdmissionRevision(f, approved)
				} else if _, err := f.service.Stop(context.Background(), f.cmd("stop-before-target-retry")); err != nil {
					t.Fatal(err)
				}
				return contract.BudgetPermit{}, contract.ErrConflict
			}
			ctx, guard, request := retryAdmissionTraffic(t, f, store)
			release, err := guard.Admit(ctx, request)
			if err == nil || release != nil || len(store.calls) != 1 || len(store.requests) != 0 || len(store.settlements) != 0 {
				t.Fatal("changed authority granted target work", release != nil, err, store.calls)
			}
			if mode == "narrowed_scope" && !errors.Is(err, contract.ErrPermission) {
				t.Fatal("retry did not reauthorize the request", err)
			}
		})
	}
}

func TestTrafficAdmissionRetriesAreBoundedAndDoNotRepeatUncertainReservations(t *testing.T) {
	for _, mode := range []string{"conflicts", "unknown_commit", "observed_permit"} {
		t.Run(mode, func(t *testing.T) {
			f := foundation(t, true, 1)
			store := &retryAdmissionStore{}
			store.hook = func(ctx context.Context, request contract.BudgetRequest, _ int) (contract.BudgetPermit, error) {
				switch mode {
				case "conflicts":
					retryAdmissionRevision(f, "")
					return contract.BudgetPermit{}, contract.ErrConflict
				case "unknown_commit":
					if _, err := store.admissionStore.ReserveBudget(ctx, request); err != nil {
						t.Fatal(err)
					}
					return contract.BudgetPermit{}, errors.New("PRIVATE lost target reservation acknowledgement")
				default:
					return contract.BudgetPermit{ID: request.ID, TaskID: request.TaskID, Fresh: false}, nil
				}
			}
			ctx, guard, request := retryAdmissionTraffic(t, f, store)
			release, err := guard.Admit(ctx, request)
			if err == nil || release != nil || strings.Contains(err.Error(), "PRIVATE") {
				t.Fatal("uncertain reservation granted or exposed target work", release != nil, err)
			}
			expected := 1
			if mode == "conflicts" {
				expected = 5
				if !errors.Is(err, contract.ErrConflict) || f.service.trafficTaskUncertain(f.id) {
					t.Fatal("confirmed conflicts became an unknown effect", err)
				}
			} else if !f.service.trafficTaskUncertain(f.id) {
				t.Fatal("uncertain target admission did not fence further work")
			}
			if len(store.calls) != expected || len(store.settlements) != 0 {
				t.Fatal("target reservation retry was unbounded or incorrectly settled", store.calls, store.settlements)
			}
			retryAdmissionSameIdentity(t, store.calls)
		})
	}
}
