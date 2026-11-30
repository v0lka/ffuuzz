package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/autopilot/contract"
)

// A transaction-like fake exercises service invariants, not SQL behavior.
type memoryStore struct {
	mu        sync.Mutex
	docs      map[string]contract.View
	keys      map[string]contract.Receipt
	snapshots map[string]contract.Snapshot
	saveHook  func(context.Context) error
	getHook   func()
}

func newMemoryStore() *memoryStore {
	return &memoryStore{docs: map[string]contract.View{}, keys: map[string]contract.Receipt{}, snapshots: map[string]contract.Snapshot{}}
}
func copyJSON[T any](value T) T {
	data, _ := json.Marshal(value)
	var out T
	_ = json.Unmarshal(data, &out)
	return out
}

func (m *memoryStore) Save(ctx context.Context, w contract.Write) (contract.Receipt, error) {
	if m.saveHook != nil {
		if err := m.saveHook(ctx); err != nil {
			return contract.Receipt{}, err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if old, ok := m.keys[w.Receipt.KeyHash]; ok {
		if old.Fingerprint != w.Receipt.Fingerprint {
			return contract.Receipt{}, contract.ErrConflict
		}
		return old, nil
	}
	if old, exists := m.docs[w.Document.Task.ID]; exists {
		if w.Create || old.Document.Task.Revision != w.ExpectedRevision || old.Document.Task.Epoch != w.Document.Task.Epoch {
			return contract.Receipt{}, contract.ErrConflict
		}
		if old.StopRequested && !w.AllowStopped {
			return contract.Receipt{}, contract.ErrStopped
		}
		old.Document = copyJSON(w.Document)
		m.docs[w.Document.Task.ID] = old
	} else {
		if !w.Create {
			return contract.Receipt{}, contract.ErrNotFound
		}
		m.docs[w.Document.Task.ID] = contract.View{Document: copyJSON(w.Document)}
	}
	m.keys[w.Receipt.KeyHash] = w.Receipt
	return w.Receipt, nil
}

func (m *memoryStore) Get(_ context.Context, id string) (*contract.View, error) {
	m.mu.Lock()
	value, exists := m.docs[id]
	m.mu.Unlock()
	if !exists {
		return nil, contract.ErrNotFound
	}
	if m.getHook != nil {
		m.getHook()
	}
	cloned := copyJSON(value)
	return &cloned, nil
}
func (m *memoryStore) List(_ context.Context, limit, offset int) ([]contract.Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	result := []contract.Task{}
	for _, value := range m.docs {
		if offset > 0 {
			offset--
			continue
		}
		if len(result) == limit {
			break
		}
		result = append(result, value.Document.Task)
	}
	return result, nil
}
func (m *memoryStore) RequestStop(_ context.Context, id string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	value, exists := m.docs[id]
	if !exists {
		return contract.ErrNotFound
	}
	value.StopRequested = true
	m.docs[id] = value
	return nil
}
func (m *memoryStore) PutSnapshot(_ context.Context, snapshot contract.Snapshot, epoch string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	task, exists := m.docs[snapshot.TaskID]
	if !exists {
		return contract.ErrNotFound
	}
	if task.Document.Task.Epoch != epoch {
		return contract.ErrConflict
	}
	key := snapshot.TaskID + snapshot.ID
	if old, exists := m.snapshots[key]; exists {
		if old.SHA256 != snapshot.SHA256 || old.Kind != snapshot.Kind {
			return contract.ErrConflict
		}
		return nil
	}
	m.snapshots[key] = copyJSON(snapshot)
	return nil
}
func (m *memoryStore) GetSnapshot(_ context.Context, taskID, id string) (*contract.Snapshot, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	value, exists := m.snapshots[taskID+id]
	if !exists {
		return nil, contract.ErrNotFound
	}
	out := copyJSON(value)
	if !out.ExpiresAt.After(time.Now()) {
		out.Content = nil
		out.Available = false
	}
	return &out, nil
}
func (m *memoryStore) Recover(_ context.Context, epoch string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, value := range m.docs {
		if value.Document.Task.State.Terminal() {
			continue
		}
		value.Document.Task.State, value.Document.Task.Epoch = contract.Interrupted, epoch
		value.Document.Task.Revision++
		for id, d := range value.Document.Delegations {
			if d.Status == "running" {
				d.Status = "interrupted"
				value.Document.Delegations[id] = d
			}
		}
		m.docs[id] = value
	}
	return nil
}
func (m *memoryStore) Compact(_ context.Context, _ time.Time, _ int) (int, error) { return 0, nil }

type fixture struct {
	service         *TaskService
	store           *memoryStore
	id, constraints string
	steps           []contract.Step
}

func foundation(t testing.TB, running bool, steps int) fixture {
	t.Helper()
	store := newMemoryStore()
	service, err := New(store, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	r, err := service.Create(context.Background(), CreateRequest{Key: "create", Goal: "Inspect selected inputs", BackendID: "local"})
	if err != nil {
		t.Fatal(err)
	}
	f := fixture{service: service, store: store, id: r.TaskID, constraints: uuid.NewString()}
	if err := service.PutSnapshot(context.Background(), contract.Snapshot{ID: f.constraints, TaskID: f.id, Kind: "constraints", Content: []byte(fixturePolicy), ExpiresAt: time.Now().Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < steps; i++ {
		f.steps = append(f.steps, contract.Step{ID: uuid.NewString(), Role: "recon", Objective: fmt.Sprintf("Inspect input %d", i), Input: json.RawMessage(`{}`), DependsOn: []string{}, Required: true})
	}
	if running {
		_, err := service.PutPlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}})
		if err != nil {
			t.Fatal(err)
		}
		_, err = service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints})
		if err != nil {
			t.Fatal(err)
		}
	}
	return f
}
func (f fixture) cmd(key string) Command {
	value, _ := f.service.Get(context.Background(), f.id)
	return Command{TaskID: f.id, Key: key, ExpectedRevision: value.Document.Task.Revision}
}
func readyResult() *contract.RoleResult {
	return &contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Inputs inspected", Data: json.RawMessage(`{}`), Limitations: []string{}, Questions: []string{}}
}

func TestCreateAndCommandIdempotenceSurviveStaleRevision(t *testing.T) {
	f := foundation(t, false, 1)
	r, err := f.service.Create(context.Background(), CreateRequest{Key: "create", Goal: "Inspect selected inputs", BackendID: "local"})
	if err != nil || r.TaskID != f.id {
		t.Fatal(r, err)
	}
	if _, err := f.service.Create(context.Background(), CreateRequest{Key: "create", Goal: "Different goal", BackendID: "local"}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
	req := MessageRequest{Command: f.cmd("message"), Text: "Proceed"}
	first, err := f.service.AddMessage(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	second, err := f.service.AddMessage(context.Background(), req)
	if err != nil || first != second {
		t.Fatal(first, second, err)
	}
	req.Text = "Changed"
	if _, err := f.service.AddMessage(context.Background(), req); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
	value, _ := f.service.Get(context.Background(), f.id)
	if len(value.Document.Messages) != 1 {
		t.Fatal(value.Document.Messages)
	}
}

func TestPlanAcceptancePreservesCallerInputAndRetryIdentity(t *testing.T) {
	f := foundation(t, false, 1)
	req := PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}
	before, _ := json.Marshal(req.Plan)
	first, err := f.service.PutPlan(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(req.Plan)
	if string(after) != string(before) {
		t.Fatal("plan acceptance mutated the caller's step slice")
	}
	second, err := f.service.PutPlan(context.Background(), req)
	if err != nil || first != second {
		t.Fatal("retry of the same plan changed command identity", err)
	}
}

func TestPlanDAGStableIdentityAndRequiredWork(t *testing.T) {
	f := foundation(t, false, 2)
	plan := contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: copyJSON(f.steps)}
	plan.Steps[0].DependsOn = []string{plan.Steps[1].ID}
	plan.Steps[1].DependsOn = []string{plan.Steps[0].ID}
	if _, err := f.service.PutPlan(context.Background(), PutPlanRequest{Command: f.cmd("bad"), Plan: plan}); !errors.Is(err, contract.ErrInvalid) {
		t.Fatal(err)
	}
	plan.Steps = copyJSON(f.steps)
	plan.Steps[0].Input = json.RawMessage(`{"n":9007199254740992}`)
	if _, err := f.service.PutPlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: plan}); err != nil {
		t.Fatal(err)
	}
	plan.Version = 2
	plan.Steps[0].Input = json.RawMessage(`{"n":9007199254740993}`)
	if _, err := f.service.PutPlan(context.Background(), PutPlanRequest{Command: f.cmd("changed"), Plan: plan}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
	plan.Steps = plan.Steps[1:]
	if _, err := f.service.PutPlan(context.Background(), PutPlanRequest{Command: f.cmd("removed"), Plan: plan}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
	if objectJSON(json.RawMessage(`{"x":1,"x":2}`), 100) || objectJSON(json.RawMessage(`{"x":{"y":1,"y":2}}`), 100) {
		t.Fatal("duplicate keys accepted")
	}
}

func TestOneDelegationAndImmutableResult(t *testing.T) {
	f := foundation(t, true, 2)
	req := AcceptDelegationRequest{Command: f.cmd("delegate"), PlanVersion: 1, StepID: f.steps[0].ID}
	r, err := f.service.AcceptDelegation(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("parallel"), PlanVersion: 1, StepID: f.steps[1].ID}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("bad-result"), DelegationID: r.EntityID, Status: "completed", Result: &contract.RoleResult{SchemaVersion: 1}}); !errors.Is(err, contract.ErrInvalid) {
		t.Fatal(err)
	}
	completed := CompleteDelegationRequest{Command: f.cmd("result"), DelegationID: r.EntityID, Status: "completed", Result: readyResult()}
	if _, err := f.service.CompleteDelegation(context.Background(), completed); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.CompleteDelegation(context.Background(), completed); err != nil {
		t.Fatal(err)
	}
	duplicate, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("other-key"), PlanVersion: 1, StepID: f.steps[0].ID})
	if err != nil || duplicate.EntityID != r.EntityID {
		t.Fatal(duplicate, err)
	}
	value, _ := f.service.Get(context.Background(), f.id)
	if len(value.Document.Delegations) != 1 || value.Document.Task.Usage.ChildLaunches != 1 || value.Document.Plans[0].Steps[0].Status != "pending" {
		t.Fatal(value)
	}
	if _, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("next-child"), PlanVersion: 1, StepID: f.steps[1].ID}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		duplicate, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd(fmt.Sprintf("observing-first-%d", i)), PlanVersion: 1, StepID: f.steps[0].ID})
		if err != nil || duplicate.EntityID != r.EntityID {
			t.Fatal(duplicate, err)
		}
	}
}

func TestStopLatchSurvivesJournalFailureAndRejectsLateSuccess(t *testing.T) {
	f := foundation(t, true, 1)
	d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("delegate"), PlanVersion: 1, StepID: f.steps[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	observing, cancel := context.WithCancel(context.Background())
	runtimeContext, err := f.service.TaskContext(observing, f.id)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if runtimeContext.Err() != nil {
		t.Fatal("observer canceled owned execution")
	}
	f.store.saveHook = func(context.Context) error { return errors.New("PRIVATE_SQL_CANARY") }
	stopped, err := f.service.Stop(context.Background(), f.cmd("stop"))
	if err != nil || !stopped.Accepted || stopped.Journaled {
		t.Fatal(stopped, err)
	}
	if runtimeContext.Err() == nil {
		t.Fatal("accepted stop did not cancel task context")
	}
	f.store.saveHook = nil
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("late"), DelegationID: d.EntityID, Status: "completed", Result: readyResult()}); err != nil {
		t.Fatal(err)
	}
	value, _ := f.service.Get(context.Background(), f.id)
	if !value.StopRequested || value.Document.Task.State != contract.Stopping || value.Document.Steps[f.steps[0].ID].Status != "cancelled" {
		t.Fatal(value)
	}
	if _, err := f.service.AcceptAction(context.Background(), AcceptActionRequest{Command: f.cmd("late-effect"), StepID: f.steps[0].ID, Kind: "campaign_start"}); !errors.Is(err, contract.ErrStopped) {
		t.Fatal(err)
	}
}

func TestStopBetweenContextReadAndRegistration(t *testing.T) {
	f := foundation(t, true, 1)
	read, release := make(chan struct{}), make(chan struct{})
	once := sync.Once{}
	f.store.getHook = func() { once.Do(func() { close(read); <-release }) }
	done := make(chan error, 1)
	go func() { _, err := f.service.TaskContext(context.Background(), f.id); done <- err }()
	<-read
	// Persist directly to isolate the race before the service registers a root.
	if err := f.store.RequestStop(context.Background(), f.id); err != nil {
		t.Fatal(err)
	}
	f.service.cancelTask(f.id)
	close(release)
	if err := <-done; !errors.Is(err, contract.ErrStopped) {
		t.Fatal(err)
	}
}

func TestStartReplacesPreparationContextWithDeadline(t *testing.T) {
	f := foundation(t, false, 1)
	before, err := f.service.TaskContext(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.PutPlan(context.Background(), PutPlanRequest{Command: f.cmd("plan"), Plan: contract.Plan{Version: 1, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 1, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	if before.Err() == nil {
		t.Fatal("preparation context retained unlimited execution lifetime")
	}
	after, err := f.service.TaskContext(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := after.Deadline(); !ok {
		t.Fatal("execution has no deadline")
	}
}

func TestFinalizeRequiresReportAndAllOwnedWorkSettled(t *testing.T) {
	f := foundation(t, true, 1)
	d, _ := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("delegate"), PlanVersion: 1, StepID: f.steps[0].ID})
	action, err := f.service.AcceptAction(context.Background(), AcceptActionRequest{Command: f.cmd("action"), StepID: f.steps[0].ID, Kind: "campaign_start"})
	if err != nil {
		t.Fatal(err)
	}
	resource, err := f.service.AttachResource(context.Background(), AttachResourceRequest{Command: f.cmd("resource"), ActionID: action.EntityID, Kind: "run", ResourceID: uuid.NewString(), RunID: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	_, err = f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("result"), DelegationID: d.EntityID, Status: "completed", Result: reportServiceReconResult(t)})
	if err != nil {
		t.Fatal(err)
	}
	report := uuid.NewString()
	if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("premature"), State: contract.Completed, ReportRef: report}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := f.service.SettleResource(context.Background(), SettleRequest{Command: f.cmd("settle-resource"), EntityID: resource.EntityID, Status: "terminal"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SettleAction(context.Background(), SettleRequest{Command: f.cmd("settle-action"), EntityID: action.EntityID, Status: "completed"}); err != nil {
		t.Fatal(err)
	}
	source := reportServiceCapture(t, f, reportServiceEmptyPorts(t))
	published, err := f.service.PublishTaskReport(context.Background(), PublishTaskReportRequest{TaskID: f.id, SourceRef: source.ID})
	if err != nil {
		t.Fatal(err)
	}
	report = published.ID
	if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("final"), State: contract.Completed, ReportRef: report}); err != nil {
		t.Fatal(err)
	}
}

func TestShutdownDrainsAcceptedStorageBeforeReturning(t *testing.T) {
	f := foundation(t, false, 1)
	entered, release := make(chan struct{}), make(chan struct{})
	f.store.saveHook = func(ctx context.Context) error { close(entered); <-release; return ctx.Err() }
	done := make(chan error, 1)
	go func() {
		_, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("message"), Text: "Queued"})
		done <- err
	}()
	<-entered
	f.service.BeginShutdown()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := f.service.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	close(release)
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := f.service.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestEventsGapSnapshotsRecoveryAndSafeErrors(t *testing.T) {
	f := foundation(t, false, 1)
	for i := 0; i < 70; i++ {
		r, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd(fmt.Sprintf("message-%d", i)), Text: "hello"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.service.ApplyMessage(context.Background(), ApplyMessageRequest{Command: f.cmd(fmt.Sprintf("apply-%d", i)), MessageID: r.EntityID}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := f.service.Events(context.Background(), f.id, 0)
	if err != nil || !page.Reset || page.Watermark != 141 {
		t.Fatal(page, err)
	}
	page, err = f.service.Events(context.Background(), f.id, page.Watermark)
	if err != nil || page.Reset || len(page.Events) != 0 {
		t.Fatal(page, err)
	}
	snapshot, err := f.service.GetSnapshot(context.Background(), f.id, f.constraints)
	if err != nil || !snapshot.Available {
		t.Fatal(snapshot, err)
	}
	snapshot.Content = []byte(strings.Replace(fixturePolicy, `"none"`, `"same_origin"`, 1))
	snapshot.SHA256 = ""
	if err := f.service.PutSnapshot(context.Background(), *snapshot); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
	newService, _ := New(f.store, func(context.Context) error { return nil })
	defer func() { _ = newService.Close(context.Background()) }()
	if err := newService.Recover(context.Background()); err != nil {
		t.Fatal(err)
	}
	value, _ := newService.Get(context.Background(), f.id)
	if value.Document.Task.State != contract.Interrupted || value.Document.Task.Epoch != newService.Epoch() {
		t.Fatal(value)
	}
	if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: Command{TaskID: f.id, Key: "old-owner", ExpectedRevision: value.Document.Task.Revision}, Text: "late"}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
	bad, _ := New(f.store, func(context.Context) error { return errors.New("PRIVATE_OWNER_SECRET") })
	defer func() { _ = bad.Close(context.Background()) }()
	_, err = bad.Create(context.Background(), CreateRequest{Key: "new", Goal: "test", BackendID: "local"})
	if !errors.Is(err, contract.ErrOwnership) || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal(err)
	}
}

func TestStopReturnsAcceptedWhileJournalWriterBlocked(t *testing.T) {
	f := foundation(t, true, 1)
	runtimeContext, err := f.service.TaskContext(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	f.store.saveHook = func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	started := time.Now()
	result, err := f.service.Stop(context.Background(), f.cmd("stop"))
	if err != nil || !result.Accepted || result.Journaled {
		t.Fatal(result, err)
	}
	if time.Since(started) > time.Second || runtimeContext.Err() == nil {
		t.Fatal("journal writer held Stop acceptance or cancellation")
	}
	f.store.saveHook = nil
}

func TestRunningChildReservesQuestionsAndAnswers(t *testing.T) {
	f := foundation(t, true, 1)
	d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("delegate"), PlanVersion: 1, StepID: f.steps[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < contract.MaxMessages-16; i++ {
		if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd(fmt.Sprintf("message-%d", i)), Text: "Captured user input"}); err != nil {
			t.Fatal(i, err)
		}
	}
	if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("overflow"), Text: "No reserved answer space"}); !errors.Is(err, contract.ErrLimit) {
		t.Fatal(err)
	}
	result := readyResult()
	result.Outcome = "needs_input"
	for i := 0; i < 8; i++ {
		result.Questions = append(result.Questions, fmt.Sprintf("Question %d?", i))
	}
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("needs-input"), DelegationID: d.EntityID, Status: "needs_input", Result: result}); err != nil {
		t.Fatal(err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	for _, message := range view.Document.Messages {
		if message.Kind != "question" {
			continue
		}
		if _, err := f.service.AnswerQuestion(context.Background(), AnswerRequest{Command: f.cmd("answer-" + message.ID), QuestionID: message.ID, Text: "Confirmed input"}); err != nil {
			t.Fatal(err)
		}
	}
	view, _ = f.service.Get(context.Background(), f.id)
	if len(view.Document.Messages) != contract.MaxMessages || view.Document.Task.State != contract.Running {
		t.Fatal(view.Document.Task.State, len(view.Document.Messages))
	}
}

func TestOrdinaryReceiptSaturationPreservesCompletionAndStop(t *testing.T) {
	f := foundation(t, true, 1)
	d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("delegate"), PlanVersion: 1, StepID: f.steps[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	message, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd("message"), Text: "Inputs fixed"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < contract.MaxOrdinaryReceipts; i++ {
		_, err := f.service.ApplyMessage(context.Background(), ApplyMessageRequest{Command: f.cmd(fmt.Sprintf("apply-%d", i)), MessageID: message.EntityID})
		if errors.Is(err, contract.ErrLimit) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if ordinaryReceipts(&view.Document) != contract.MaxOrdinaryReceipts {
		t.Fatal(len(view.Document.Receipts))
	}
	result := readyResult()
	result.Data = json.RawMessage(`{"details":"` + strings.Repeat("x", 30000) + `"}`)
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("large-result"), DelegationID: d.EntityID, Status: "completed", Result: result}); err != nil {
		t.Fatal(err)
	}
	stopped, err := f.service.Stop(context.Background(), f.cmd("stop"))
	if err != nil || !stopped.Accepted {
		t.Fatal(stopped, err)
	}
	if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("final"), State: contract.Cancelled}); err != nil {
		t.Fatal(err)
	}
}

func TestCanonicalJSONRejectsInvalidUTF8(t *testing.T) {
	if objectJSON(json.RawMessage{'{', '"', 'x', '"', ':', '"', 0xff, '"', '}'}, 100) {
		t.Fatal("invalid UTF-8 was replaced before identity validation")
	}
}

func TestAcceptedChildMayReturnQuestionsWhileAnotherQuestionPending(t *testing.T) {
	f := foundation(t, true, 1)
	d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("delegate"), PlanVersion: 1, StepID: f.steps[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.AskQuestion(context.Background(), MessageRequest{Command: f.cmd("ask"), Text: "Should existing work continue?"}); err != nil {
		t.Fatal(err)
	}
	result := readyResult()
	result.Outcome = "needs_input"
	for i := 0; i < 8; i++ {
		result.Questions = append(result.Questions, fmt.Sprintf("Input question %d?", i))
	}
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("result"), DelegationID: d.EntityID, Status: "needs_input", Result: result}); err != nil {
		t.Fatal(err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	if unansweredQuestions(&view.Document) != 9 {
		t.Fatal(view.Document.Messages)
	}
	for _, question := range view.Document.Messages {
		if _, err := f.service.AnswerQuestion(context.Background(), AnswerRequest{Command: f.cmd("answer-" + question.ID), QuestionID: question.ID, Text: "Accepted answer"}); err != nil {
			t.Fatal(err)
		}
	}
	view, _ = f.service.Get(context.Background(), f.id)
	if unansweredQuestions(&view.Document) != 0 || view.Document.Task.State != contract.Running {
		t.Fatal(view.Document.Task.State)
	}
}

func TestUnknownWorkFencesNewWorkAndCannotRegressToAccepted(t *testing.T) {
	f := foundation(t, true, 2)
	d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("delegate"), PlanVersion: 1, StepID: f.steps[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	a, err := f.service.AcceptAction(context.Background(), AcceptActionRequest{Command: f.cmd("action"), StepID: f.steps[0].ID, Kind: "campaign_start"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := f.service.AttachResource(context.Background(), AttachResourceRequest{Command: f.cmd("resource"), ActionID: a.EntityID, Kind: "run", ResourceID: uuid.NewString(), RunID: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SettleAction(context.Background(), SettleRequest{Command: f.cmd("unknown-action"), EntityID: a.EntityID, Status: "unknown"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SettleResource(context.Background(), SettleRequest{Command: f.cmd("unknown-resource"), EntityID: r.EntityID, Status: "unknown"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SettleAction(context.Background(), SettleRequest{Command: f.cmd("regress-action"), EntityID: a.EntityID, Status: "accepted"}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := f.service.SettleResource(context.Background(), SettleRequest{Command: f.cmd("regress-resource"), EntityID: r.EntityID, Status: "reserved"}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := f.service.AcceptAction(context.Background(), AcceptActionRequest{Command: f.cmd("new-action"), StepID: f.steps[0].ID, Kind: "campaign_start"}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("failed"), DelegationID: d.EntityID, Status: "failed"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("new-child"), PlanVersion: 1, StepID: f.steps[1].ID}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("fake-cleanup"), State: contract.Partial}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal(err)
	}
	if _, err := f.service.SettleAction(context.Background(), SettleRequest{Command: f.cmd("observed-action"), EntityID: a.EntityID, Status: "failed"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.SettleResource(context.Background(), SettleRequest{Command: f.cmd("observed-resource"), EntityID: r.EntityID, Status: "terminal"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("resolved-child"), PlanVersion: 1, StepID: f.steps[1].ID}); err != nil {
		t.Fatal(err)
	}
}

func TestLateResourceIdentityUsesReservedDocumentHeadroom(t *testing.T) {
	f := foundation(t, false, 20)
	for i := range f.steps {
		f.steps[i].Input = json.RawMessage(`{"selected":"` + strings.Repeat("x", 28000) + `"}`)
	}
	for version := int64(1); version <= 2; version++ {
		if _, err := f.service.PutPlan(context.Background(), PutPlanRequest{Command: f.cmd(fmt.Sprintf("plan-%d", version)), Plan: contract.Plan{Version: version, ConstraintsRef: f.constraints, Steps: f.steps}}); err != nil {
			t.Fatal(version, err)
		}
	}
	if _, err := f.service.Start(context.Background(), StartRequest{Command: f.cmd("start"), PlanVersion: 2, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	d, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("delegate"), PlanVersion: 2, StepID: f.steps[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	a, err := f.service.AcceptAction(context.Background(), AcceptActionRequest{Command: f.cmd("action"), StepID: f.steps[0].ID, Kind: "campaign_start"})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 112; i++ {
		_, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd(fmt.Sprintf("fill-%d", i)), Text: strings.Repeat("x", 4096)})
		if errors.Is(err, contract.ErrLimit) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	result := readyResult()
	result.Data = json.RawMessage(`{"details":"` + strings.Repeat("x", 30000) + `"}`)
	if _, err := f.service.CompleteDelegation(context.Background(), CompleteDelegationRequest{Command: f.cmd("result"), DelegationID: d.EntityID, Status: "completed", Result: result}); err != nil {
		t.Fatal(err)
	}
	view, _ := f.service.Get(context.Background(), f.id)
	raw, _ := json.Marshal(view.Document)
	if len(raw) <= contract.MaxDocumentBytes-(256<<10) {
		t.Fatal("fixture did not enter reserved document space", len(raw))
	}
	if _, err := f.service.AttachResource(context.Background(), AttachResourceRequest{Command: f.cmd("late-identity"), ActionID: a.EntityID, Kind: "run", ResourceID: uuid.NewString(), RunID: uuid.NewString()}); err != nil {
		t.Fatal(err)
	}
}
