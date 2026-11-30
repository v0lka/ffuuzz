package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/tools"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
)

type factoryRaceCaller func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error)

func (f factoryRaceCaller) Call(ctx context.Context, req spark.ChatRequest) (*spark.ChatResponse, error) {
	return f(ctx, req)
}

type factoryRaceAnswer struct {
	observation DelegationObservation
	err         error
}

func factoryRaceFinish() *spark.ChatResponse {
	answer := `{"schema_version":1,"outcome":"ready","summary":"Selected inputs inspected","data":{"operation_refs":[],"exchange_refs":[],"setup_dependencies":[],"coverage":{"usable_operation_refs":[],"missing_inputs":[]}},"limitations":[],"questions":[]}`
	input, _ := json.Marshal(map[string]string{"answer": answer})
	return &spark.ChatResponse{StopReason: "tool_use", Message: spark.Message{Role: "assistant", ToolCalls: []spark.ToolCall{{ID: "finish-call", Name: "finish", Input: input}}}}
}

func factoryRacePorts(t *testing.T, f fixture, caller factoryRaceCaller) RolePorts {
	t.Helper()
	inputID := uuid.NewString()
	if err := f.service.PutSnapshot(context.Background(), contract.Snapshot{ID: inputID, TaskID: f.id, Kind: "input", Content: []byte(`{"selected":[]}`), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	return RolePorts{
		Model: func(context.Context, string, int) (RoleModel, error) {
			return RoleModel{Caller: caller, ModelIdentity: "fixture-model", OutputTokens: 2048}, nil
		},
		Prepare: func(context.Context, RolePreparation) (roles.RoleInput, error) {
			return roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: inputID}}}, nil
		},
		Tools:          func(context.Context, RoleBinding) ([]tools.Tool, error) { return nil, nil },
		ValidateResult: func(context.Context, RoleBinding, *contract.RoleResult) error { return nil },
		Cleanup:        func(context.Context, RoleBinding) error { return nil },
	}
}

func factoryRaceNew(t *testing.T, f fixture, ports RolePorts) *RoleFactory {
	t.Helper()
	factory, err := NewRoleFactory(f.service, ports, RoleFactoryOptions{ContextTokens: 32768, CleanupTimeout: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return factory
}

func factoryRaceRequest(f fixture, step int) DelegateRoleRequest {
	return DelegateRoleRequest{TaskID: f.id, PlanVersion: 1, StepID: f.steps[step].ID}
}

func factoryRaceAsync(factory *RoleFactory, ctx context.Context, req DelegateRoleRequest) <-chan factoryRaceAnswer {
	answers := make(chan factoryRaceAnswer, 1)
	go func() {
		observation, err := factory.DelegateRole(ctx, req)
		answers <- factoryRaceAnswer{observation, err}
	}()
	return answers
}

func factoryRaceReceive[T any](t *testing.T, channel <-chan T) T {
	t.Helper()
	select {
	case value := <-channel:
		return value
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for role synchronization")
		var zero T
		return zero
	}
}

func TestRoleFactoryConcurrentObserversAcrossFactoriesLaunchOneChild(t *testing.T) {
	f := foundation(t, true, 1)
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int64
	ports := factoryRacePorts(t, f, func(ctx context.Context, _ spark.ChatRequest) (*spark.ChatResponse, error) {
		if calls.Add(1) == 1 {
			close(entered)
		}
		select {
		case <-release:
			return factoryRaceFinish(), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	first, second := factoryRaceNew(t, f, ports), factoryRaceNew(t, f, ports)
	req := factoryRaceRequest(f, 0)
	answers := []<-chan factoryRaceAnswer{factoryRaceAsync(first, context.Background(), req)}
	factoryRaceReceive(t, entered)
	for range 7 {
		answers = append(answers, factoryRaceAsync(second, context.Background(), req))
	}
	close(release)
	var delegationID string
	for _, answer := range answers {
		got := factoryRaceReceive(t, answer)
		if got.err != nil || got.observation.Status != "completed" || got.observation.ResultRef == nil {
			t.Fatalf("unexpected completion: %#v %v", got.observation, got.err)
		}
		if delegationID == "" {
			delegationID = got.observation.DelegationID
		} else if delegationID != got.observation.DelegationID {
			t.Fatal("observers received different delegations")
		}
	}
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil || calls.Load() != 1 || len(view.Document.Delegations) != 1 || view.Document.Task.Usage.ChildLaunches != 1 {
		t.Fatalf("calls=%d view=%#v error=%v", calls.Load(), view, err)
	}
}

func TestRoleFactoryObserverCancellationDoesNotCancelAcceptedChild(t *testing.T) {
	f := foundation(t, true, 1)
	entered, release := make(chan context.Context, 1), make(chan struct{})
	var calls atomic.Int64
	ports := factoryRacePorts(t, f, func(ctx context.Context, _ spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		entered <- ctx
		select {
		case <-release:
			return factoryRaceFinish(), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	first, second := factoryRaceNew(t, f, ports), factoryRaceNew(t, f, ports)
	observer, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := factoryRaceRequest(f, 0)
	answer := factoryRaceAsync(first, observer, req)
	modelCtx := factoryRaceReceive(t, entered)
	cancel()
	if got := factoryRaceReceive(t, answer); !errors.Is(got.err, context.Canceled) {
		t.Fatalf("observer cancellation was lost: %v", got.err)
	}
	if modelCtx.Err() != nil {
		t.Fatalf("observer cancelled accepted child: %v", modelCtx.Err())
	}
	answer = factoryRaceAsync(second, context.Background(), req)
	close(release)
	if got := factoryRaceReceive(t, answer); got.err != nil || got.observation.Status != "completed" || calls.Load() != 1 {
		t.Fatalf("reattached observer: %#v, calls=%d", got, calls.Load())
	}
}

type factoryRaceOwned struct{ action, resource string }

func factoryRaceCommand(ctx context.Context, service *TaskService, taskID, key string) (Command, error) {
	view, err := service.Get(ctx, taskID)
	if err != nil {
		return Command{}, err
	}
	return Command{TaskID: taskID, Key: key, ExpectedRevision: view.Document.Task.Revision}, nil
}

func factoryRaceAttach(ctx context.Context, f fixture, binding RoleBinding) (factoryRaceOwned, error) {
	cmd, err := factoryRaceCommand(ctx, f.service, f.id, "owned-action")
	if err != nil {
		return factoryRaceOwned{}, err
	}
	action, err := f.service.AcceptAction(ctx, AcceptActionRequest{Command: cmd, StepID: binding.StepID, Kind: "campaign_start"})
	if err != nil {
		return factoryRaceOwned{}, err
	}
	cmd, err = factoryRaceCommand(ctx, f.service, f.id, "owned-resource")
	if err != nil {
		return factoryRaceOwned{}, err
	}
	resource, err := f.service.AttachResource(ctx, AttachResourceRequest{Command: cmd, ActionID: action.EntityID, Kind: "run", ResourceID: uuid.NewString(), RunID: uuid.NewString()})
	return factoryRaceOwned{action.EntityID, resource.EntityID}, err
}

func factoryRaceSettle(ctx context.Context, f fixture, owned factoryRaceOwned) error {
	// Stop journal repair can update the same aggregate concurrently. Retain the
	// command key and factual outcome while refreshing only the CAS revision.
	for _, action := range []bool{false, true} {
		var err error
		for range 8 {
			key, entityID, status := "cleanup-resource", owned.resource, "terminal"
			if action {
				key, entityID, status = "cleanup-action", owned.action, "cancelled"
			}
			var cmd Command
			cmd, err = factoryRaceCommand(ctx, f.service, f.id, key)
			if err != nil {
				return err
			}
			if action {
				_, err = f.service.SettleAction(ctx, SettleRequest{Command: cmd, EntityID: entityID, Status: status})
			} else {
				_, err = f.service.SettleResource(ctx, SettleRequest{Command: cmd, EntityID: entityID, Status: status})
			}
			if !errors.Is(err, contract.ErrConflict) {
				break
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func TestRoleFactoryStopCancelsChildAndCommitsCleanup(t *testing.T) {
	f := foundation(t, true, 1)
	entered := make(chan struct{})
	var owned factoryRaceOwned
	var cleanupCalls atomic.Int64
	ports := factoryRacePorts(t, f, func(ctx context.Context, _ spark.ChatRequest) (*spark.ChatResponse, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	ports.Tools = func(ctx context.Context, binding RoleBinding) ([]tools.Tool, error) {
		var err error
		owned, err = factoryRaceAttach(ctx, f, binding)
		return nil, err
	}
	ports.Cleanup = func(ctx context.Context, _ RoleBinding) error {
		cleanupCalls.Add(1)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return factoryRaceSettle(ctx, f, owned)
	}
	factory := factoryRaceNew(t, f, ports)
	answer := factoryRaceAsync(factory, context.Background(), factoryRaceRequest(f, 0))
	factoryRaceReceive(t, entered)
	stop, err := f.service.Stop(context.Background(), f.cmd("stop-role"))
	if err != nil || !stop.Accepted {
		t.Fatal(stop, err)
	}
	got := factoryRaceReceive(t, answer)
	if got.err != nil || got.observation.Status != "cancelled" || got.observation.ResultRef != nil || got.observation.CleanupPending || cleanupCalls.Load() != 1 {
		t.Fatalf("cleanup result=%#v error=%v cleanups=%d", got.observation, got.err, cleanupCalls.Load())
	}
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil || view.Document.Resources[owned.resource].Status != "terminal" || view.Document.Actions[owned.action].Status != "cancelled" || view.Document.Task.State != contract.Stopping {
		t.Fatal(view, err)
	}
}

func TestRoleFactoryShutdownDrainsControlWorkAndRejectsNewEffects(t *testing.T) {
	f := foundation(t, true, 1)
	entered, cleaned := make(chan struct{}), make(chan error, 1)
	var owned factoryRaceOwned
	ports := factoryRacePorts(t, f, func(ctx context.Context, _ spark.ChatRequest) (*spark.ChatResponse, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	ports.Tools = func(ctx context.Context, binding RoleBinding) ([]tools.Tool, error) {
		var err error
		owned, err = factoryRaceAttach(ctx, f, binding)
		return nil, err
	}
	ports.Cleanup = func(ctx context.Context, binding RoleBinding) error {
		cmd, err := factoryRaceCommand(ctx, f.service, f.id, "new-effect-after-shutdown")
		if err == nil {
			_, err = f.service.AcceptAction(ctx, AcceptActionRequest{Command: cmd, StepID: binding.StepID, Kind: "campaign_start"})
			if !errors.Is(err, contract.ErrClosed) {
				err = errors.New("shutdown cleanup admitted a new effect")
			} else {
				err = factoryRaceSettle(ctx, f, owned)
			}
		}
		cleaned <- err
		return err
	}
	factory := factoryRaceNew(t, f, ports)
	answer := factoryRaceAsync(factory, context.Background(), factoryRaceRequest(f, 0))
	factoryRaceReceive(t, entered)
	f.service.BeginShutdown()
	if err := factoryRaceReceive(t, cleaned); err != nil {
		t.Fatal("shutdown prevented admitted cleanup:", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := f.service.Close(ctx); err != nil {
		t.Fatal(err)
	}
	_ = factoryRaceReceive(t, answer) // A closed public observer may return ErrClosed.
	view, err := f.store.Get(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	d, ok := findDelegation(&view.Document, f.steps[0].ID)
	if !ok || d.Status != "cancelled" || d.CleanupPending || view.Document.Resources[owned.resource].Status != "terminal" || len(view.Document.Actions) != 1 {
		t.Fatalf("shutdown closed before bookkeeping: %#v", view.Document)
	}
}

type factoryRaceStore struct {
	*memoryStore
	save func(context.Context, contract.Write) (contract.Receipt, error)
	get  func(context.Context, string) (*contract.View, error)
}

func (s *factoryRaceStore) Save(ctx context.Context, write contract.Write) (contract.Receipt, error) {
	return s.save(ctx, write)
}

func (s *factoryRaceStore) Get(ctx context.Context, id string) (*contract.View, error) {
	if s.get != nil {
		return s.get(ctx, id)
	}
	return s.memoryStore.Get(ctx, id)
}

func TestRoleFactoryLostAcceptanceAcknowledgementKeepsOriginalDispatcher(t *testing.T) {
	f := foundation(t, true, 1)
	var lost sync.Once
	var calls atomic.Int64
	ports := factoryRacePorts(t, f, func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		return factoryRaceFinish(), nil
	})
	f.service.store = &factoryRaceStore{memoryStore: f.store, save: func(ctx context.Context, write contract.Write) (contract.Receipt, error) {
		receipt, err := f.store.Save(ctx, write)
		if err == nil && write.Receipt.Kind == "delegation_accepted" {
			lost.Do(func() { err = errors.New("commit acknowledgement was lost") })
		}
		return receipt, err
	}}
	first, second := factoryRaceNew(t, f, ports), factoryRaceNew(t, f, ports)
	req := factoryRaceRequest(f, 0)
	initial, err := first.DelegateRole(context.Background(), req)
	if err != nil || initial.Status != "completed" {
		t.Fatal(initial, err)
	}
	repeated, err := second.DelegateRole(context.Background(), req)
	if err != nil || repeated.DelegationID != initial.DelegationID || repeated.Status != "completed" || calls.Load() != 1 {
		t.Fatal(initial, repeated, calls.Load(), err)
	}
}

func TestRoleFactoryPreparationFailureDoesNotConsumeChildAdmission(t *testing.T) {
	for _, failingPort := range []string{"prepare", "backend"} {
		t.Run(failingPort, func(t *testing.T) {
			f := foundation(t, true, 1)
			var calls atomic.Int64
			ports := factoryRacePorts(t, f, func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls.Add(1)
				return factoryRaceFinish(), nil
			})
			if failingPort == "prepare" {
				ports.Prepare = func(context.Context, RolePreparation) (roles.RoleInput, error) {
					return roles.RoleInput{}, contract.ErrPermission
				}
			} else {
				ports.Model = func(context.Context, string, int) (RoleModel, error) {
					return RoleModel{}, contract.ErrRoleUnavailable
				}
			}
			factory := factoryRaceNew(t, f, ports)
			if got, err := factory.DelegateRole(context.Background(), factoryRaceRequest(f, 0)); err == nil || got.Status == "completed" {
				t.Fatal(got, err)
			}
			view, err := f.service.Get(context.Background(), f.id)
			if err != nil || len(view.Document.Delegations) != 0 || view.Document.Task.Usage.ChildLaunches != 0 || calls.Load() != 0 {
				t.Fatal(view, calls.Load(), err)
			}
		})
	}
}

func TestRoleFactoryCleanupFailureOrPanicRetainsUnknownOwnership(t *testing.T) {
	for _, panicCleanup := range []bool{false, true} {
		t.Run(map[bool]string{false: "error", true: "panic"}[panicCleanup], func(t *testing.T) {
			f := foundation(t, true, 2)
			var calls atomic.Int64
			var owned factoryRaceOwned
			ports := factoryRacePorts(t, f, func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
				calls.Add(1)
				return nil, contract.ErrRoleUnavailable
			})
			ports.Tools = func(ctx context.Context, binding RoleBinding) ([]tools.Tool, error) {
				var err error
				owned, err = factoryRaceAttach(ctx, f, binding)
				return nil, err
			}
			ports.Cleanup = func(context.Context, RoleBinding) error {
				if panicCleanup {
					panic("adapter panicked")
				}
				return errors.New("resource terminal status is unknown")
			}
			factory := factoryRaceNew(t, f, ports)
			observation, err := factory.DelegateRole(context.Background(), factoryRaceRequest(f, 0))
			if err != nil || observation.Status != "failed" || !observation.CleanupPending || observation.Error == nil || observation.ResultRef != nil {
				t.Fatal(observation, err)
			}
			view, err := f.service.Get(context.Background(), f.id)
			if err != nil || view.Document.Actions[owned.action].Status != "unknown" || view.Document.Resources[owned.resource].Status != "unknown" {
				t.Fatal(view, err)
			}
			if _, err := factory.DelegateRole(context.Background(), factoryRaceRequest(f, 1)); !errors.Is(err, contract.ErrConflict) || calls.Load() != 1 {
				t.Fatalf("unresolved work failed to fence next step: %v, calls=%d", err, calls.Load())
			}
		})
	}
}

func TestRoleFactoryCompletionMustCommitBeforeObserversSeeSuccess(t *testing.T) {
	f := foundation(t, true, 1)
	var calls, completionWrites atomic.Int64
	blocked, release := make(chan struct{}), make(chan struct{})
	ports := factoryRacePorts(t, f, func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		return factoryRaceFinish(), nil
	})
	f.service.store = &factoryRaceStore{memoryStore: f.store, save: func(ctx context.Context, write contract.Write) (contract.Receipt, error) {
		if write.Receipt.Kind == "delegation_completed" {
			n := completionWrites.Add(1)
			if n == 1 {
				close(blocked)
				select {
				case <-release:
				case <-ctx.Done():
					return contract.Receipt{}, ctx.Err()
				}
			}
			if n <= 2 {
				return contract.Receipt{}, contract.ErrConflict
			}
		}
		return f.store.Save(ctx, write)
	}}
	factory := factoryRaceNew(t, f, ports)
	answer := factoryRaceAsync(factory, context.Background(), factoryRaceRequest(f, 0))
	factoryRaceReceive(t, blocked)
	view, err := f.store.Get(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	d, ok := findDelegation(&view.Document, f.steps[0].ID)
	if !ok || d.Status != "running" || d.Result != nil {
		t.Fatal("SDK result was published before commit", d)
	}
	select {
	case got := <-answer:
		t.Fatalf("observer returned before commit: %#v", got)
	default:
	}
	close(release)
	got := factoryRaceReceive(t, answer)
	if got.err != nil || got.observation.Status != "completed" || calls.Load() != 1 || completionWrites.Load() != 3 {
		t.Fatalf("completion retries re-executed child: %#v calls=%d writes=%d", got, calls.Load(), completionWrites.Load())
	}
}

func TestRoleFactoryFailedCompletionCommitNeverRelaunchesChild(t *testing.T) {
	f := foundation(t, true, 1)
	var calls atomic.Int64
	ports := factoryRacePorts(t, f, func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls.Add(1)
		return factoryRaceFinish(), nil
	})
	f.service.store = &factoryRaceStore{memoryStore: f.store, save: func(ctx context.Context, write contract.Write) (contract.Receipt, error) {
		if write.Receipt.Kind == "delegation_completed" {
			return contract.Receipt{}, errors.New("storage is unavailable")
		}
		return f.store.Save(ctx, write)
	}}
	factory := factoryRaceNew(t, f, ports)
	req := factoryRaceRequest(f, 0)
	if got, err := factory.DelegateRole(context.Background(), req); err == nil || got.Status == "completed" {
		t.Fatal("uncommitted result was successful", got, err)
	}
	if got, err := factory.DelegateRole(context.Background(), req); err == nil || got.Status == "completed" || calls.Load() != 1 {
		t.Fatal("duplicate replayed an accepted child", got, calls.Load(), err)
	}
	view, err := f.store.Get(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	d, ok := findDelegation(&view.Document, req.StepID)
	if !ok || d.Status != "running" || d.Result != nil {
		t.Fatal("failed commit changed persisted result", d)
	}
}

func TestRoleFactoryLostAcceptanceConfirmationReconcilesWithoutDispatch(t *testing.T) {
	f := foundation(t, true, 1)
	var modelCalls, preparations, toolBindings, cleanups atomic.Int64
	ports := factoryRacePorts(t, f, func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		modelCalls.Add(1)
		return factoryRaceFinish(), nil
	})
	prepare := ports.Prepare
	ports.Prepare = func(ctx context.Context, input RolePreparation) (roles.RoleInput, error) {
		preparations.Add(1)
		return prepare(ctx, input)
	}
	ports.Tools = func(context.Context, RoleBinding) ([]tools.Tool, error) {
		toolBindings.Add(1)
		return nil, nil
	}
	ports.Cleanup = func(context.Context, RoleBinding) error {
		cleanups.Add(1)
		return nil
	}
	var accepted, lostRead atomic.Bool
	f.service.store = &factoryRaceStore{memoryStore: f.store,
		save: func(ctx context.Context, write contract.Write) (contract.Receipt, error) {
			receipt, err := f.store.Save(ctx, write)
			if err == nil && write.Receipt.Kind == "delegation_accepted" {
				accepted.Store(true)
			}
			return receipt, err
		},
		get: func(ctx context.Context, id string) (*contract.View, error) {
			if accepted.Load() && f.service.admittedControl(ctx) && lostRead.CompareAndSwap(false, true) {
				return nil, errors.New("acceptance confirmation read is unavailable")
			}
			return f.store.Get(ctx, id)
		},
	}
	factory := factoryRaceNew(t, f, ports)
	req := factoryRaceRequest(f, 0)
	observation, err := factory.DelegateRole(context.Background(), req)
	if err != nil || observation.Status != "interrupted" || observation.ResultRef != nil || observation.Error == nil || observation.Error.Code != "INTERRUPTED" {
		t.Fatalf("orphan was not factually interrupted: %#v %v", observation, err)
	}
	if !lostRead.Load() || modelCalls.Load() != 0 || preparations.Load() != 1 || toolBindings.Load() != 0 || cleanups.Load() != 1 {
		t.Fatalf("reconciliation dispatched ordinary work: calls=%d prepare=%d tools=%d cleanups=%d lost=%t", modelCalls.Load(), preparations.Load(), toolBindings.Load(), cleanups.Load(), lostRead.Load())
	}
	repeated, err := factory.DelegateRole(context.Background(), req)
	if err != nil || repeated.Status != "interrupted" || repeated.DelegationID != observation.DelegationID || modelCalls.Load() != 0 || cleanups.Load() != 1 {
		t.Fatal(repeated, err)
	}
}

func TestRoleFactoryRestoredStorageReconcilesWithoutRepeatingInference(t *testing.T) {
	f := foundation(t, true, 1)
	var modelCalls, modelBindings, preparations, toolBindings atomic.Int64
	ports := factoryRacePorts(t, f, func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		modelCalls.Add(1)
		return factoryRaceFinish(), nil
	})
	model, prepare := ports.Model, ports.Prepare
	ports.Model = func(ctx context.Context, taskID string, contextTokens int) (RoleModel, error) {
		modelBindings.Add(1)
		return model(ctx, taskID, contextTokens)
	}
	ports.Prepare = func(ctx context.Context, input RolePreparation) (roles.RoleInput, error) {
		preparations.Add(1)
		return prepare(ctx, input)
	}
	ports.Tools = func(context.Context, RoleBinding) ([]tools.Tool, error) {
		toolBindings.Add(1)
		return nil, nil
	}
	var unavailable atomic.Bool
	unavailable.Store(true)
	f.service.store = &factoryRaceStore{memoryStore: f.store, save: func(ctx context.Context, write contract.Write) (contract.Receipt, error) {
		if unavailable.Load() && write.Receipt.Kind == "delegation_completed" {
			return contract.Receipt{}, errors.New("completion storage is unavailable")
		}
		return f.store.Save(ctx, write)
	}}
	factory := factoryRaceNew(t, f, ports)
	req := factoryRaceRequest(f, 0)
	if got, err := factory.DelegateRole(context.Background(), req); err == nil || got.Status == "completed" {
		t.Fatal("uncommitted candidate was published", got, err)
	}
	unavailable.Store(false)
	// A new factory shares only durable delegation state and the service owner.
	// It may reconcile that identity, but cannot recreate the agent execution.
	repeated, err := factoryRaceNew(t, f, ports).DelegateRole(context.Background(), req)
	if err != nil || repeated.Status != "interrupted" || repeated.ResultRef != nil || repeated.Error == nil || repeated.Error.Code != "INTERRUPTED" {
		t.Fatal(repeated, err)
	}
	if modelCalls.Load() != 1 || modelBindings.Load() != 1 || preparations.Load() != 1 || toolBindings.Load() != 1 {
		t.Fatalf("restored storage re-dispatched work: calls=%d bindings=%d prepare=%d tools=%d", modelCalls.Load(), modelBindings.Load(), preparations.Load(), toolBindings.Load())
	}
	view, err := f.store.Get(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	d, ok := findDelegation(&view.Document, req.StepID)
	if !ok || d.Status != "interrupted" || d.Result != nil || view.Document.Task.Usage.ChildLaunches != 1 {
		t.Fatal("uncertain completion was reinterpreted as success", d)
	}
}

func TestRoleFactoryCancelledValidationCannotCommitReadyCandidate(t *testing.T) {
	f := foundation(t, true, 1)
	validating := make(chan struct{})
	var modelCalls, cleanups atomic.Int64
	ports := factoryRacePorts(t, f, func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		modelCalls.Add(1)
		return factoryRaceFinish(), nil
	})
	ports.ValidateResult = func(ctx context.Context, _ RoleBinding, _ *contract.RoleResult) error {
		close(validating)
		<-ctx.Done()
		return nil // A port's nil cannot override root cancellation.
	}
	ports.Cleanup = func(context.Context, RoleBinding) error {
		cleanups.Add(1)
		return nil
	}
	answer := factoryRaceAsync(factoryRaceNew(t, f, ports), context.Background(), factoryRaceRequest(f, 0))
	factoryRaceReceive(t, validating)
	// This models cancellation on a task policy/budget boundary before the
	// separate Stop journal exists; a late valid candidate must still be refused.
	f.service.cancelTask(f.id)
	got := factoryRaceReceive(t, answer)
	if got.err != nil || got.observation.Status != "cancelled" || got.observation.ResultRef != nil || got.observation.Error == nil || modelCalls.Load() != 1 || cleanups.Load() != 1 {
		t.Fatal(got, modelCalls.Load(), cleanups.Load())
	}
	view, err := f.store.Get(context.Background(), f.id)
	if err != nil || view.StopRequested {
		t.Fatal("test depended on the Stop latch instead of context fencing", view, err)
	}
}
