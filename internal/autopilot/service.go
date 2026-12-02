// Package autopilot owns durable task rules and bounded role dispatch.
package autopilot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/traffic"
)

// TaskService accepts typed commands; Planner will choose which commands to use.
type TaskService struct {
	store              contract.Store
	owner              func(context.Context) error
	epoch              string
	mu                 sync.Mutex
	closed             bool
	root               context.Context
	cancel             context.CancelFunc
	tasks              map[string]taskRoot
	generation         uint64
	wg                 sync.WaitGroup
	done               chan struct{}
	databaseDrainDone  chan struct{}
	budgets            contract.BudgetStore
	inference          chan struct{}
	lanes              map[string]*traffic.Controller
	roleRuns           map[string]*roleRun
	plannerRuns        map[string]*plannerRun
	fuzzerRuns         map[string]*fuzzerRun
	attempts           contract.AttemptStore
	attemptTraffic     map[string]*attemptTrafficBinding
	attemptRuns        map[string]*attemptLifecycle
	attemptSettlements map[string]pendingAttemptSettlement
	trafficFaults      map[string]bool
}

type taskRoot struct {
	ctx      context.Context
	cancel   context.CancelFunc
	deadline time.Time
	revision int64
}

func New(store contract.Store, ownerCheck func(context.Context) error) (*TaskService, error) {
	if store == nil || ownerCheck == nil {
		return nil, public(contract.ErrInvalid)
	}
	ctx, cancel := context.WithCancel(context.Background())
	budgets, _ := store.(contract.BudgetStore)
	attempts, _ := store.(contract.AttemptStore)
	return &TaskService{store: store, owner: ownerCheck, epoch: uuid.NewString(), root: ctx, cancel: cancel, tasks: make(map[string]taskRoot), done: make(chan struct{}), databaseDrainDone: make(chan struct{}), budgets: budgets, attempts: attempts, inference: make(chan struct{}, 1), lanes: make(map[string]*traffic.Controller), roleRuns: make(map[string]*roleRun), plannerRuns: make(map[string]*plannerRun)}, nil
}

func (s *TaskService) Epoch() string { return s.epoch }

// Recover never dispatches accepted work. CLI calls it before starting producers.
func (s *TaskService) Recover(ctx context.Context) error {
	ctx, finish, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer finish()
	if err := s.check(ctx); err != nil {
		return err
	}
	return public(s.store.Recover(ctx, s.epoch))
}

func (s *TaskService) BeginShutdown() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		s.cancel()
		for _, root := range s.tasks {
			root.cancel()
		}
		clear(s.tasks)
		for _, lane := range s.lanes {
			_ = lane.Close(context.Background())
		}
		clear(s.lanes)
		// Retain SQL for accepted cleanup even if the shared wait ends first.
		drain := time.AfterFunc(5*time.Second, func() { close(s.databaseDrainDone) })
		go func() {
			s.wg.Wait()
			if drain.Stop() {
				close(s.databaseDrainDone)
			}
			close(s.done)
		}()
	}
}

func (s *TaskService) Close(ctx context.Context) error {
	s.BeginShutdown()
	select {
	case <-s.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// DatabaseDrainDone closes when accepted work returns or the bounded SQL hold expires.
func (s *TaskService) DatabaseDrainDone() <-chan struct{} { return s.databaseDrainDone }

func (s *TaskService) begin(ctx context.Context) (context.Context, func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, public(err)
	}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, nil, public(contract.ErrClosed)
	}
	s.wg.Add(1)
	s.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.root, cancel)
	return ctx, func() { stop(); cancel(); s.wg.Done() }, nil
}

// TaskContext belongs to the service, never to the observing request. This
// foundation creates cancellation roots only; no agent or effect is started.
func (s *TaskService) TaskContext(ctx context.Context, id string) (context.Context, error) {
	for attempt := 0; attempt < 5; attempt++ {
		if s.fuzzerTaskUncertain(id) || s.trafficTaskUncertain(id) {
			return nil, public(contract.ErrInterrupted)
		}
		s.mu.Lock()
		generation := s.generation
		s.mu.Unlock()
		v, err := s.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if s.budgets != nil {
			budget, err := s.budgets.GetBudget(ctx, id)
			if err != nil {
				return nil, public(err)
			}
			if budget.Exhausted {
				s.retireTask(id)
				return nil, public(contract.ErrBudget)
			}
		}
		if v.StopRequested || v.Document.Task.State.Terminal() || v.Document.Task.Epoch != s.epoch {
			s.retireTask(id)
			return nil, public(contract.ErrStopped)
		}
		if v.Document.ReportSeal != nil {
			return nil, public(contract.ErrConflict)
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return nil, public(contract.ErrClosed)
		}
		if generation != s.generation {
			s.mu.Unlock()
			continue
		}
		if _, ok := s.tasks[id]; ok {
			root := s.taskContextLocked(v.Document.Task)
			s.mu.Unlock()
			return root, nil
		}
		for taskID, root := range s.tasks {
			if root.ctx.Err() != nil {
				delete(s.tasks, taskID)
			}
		}
		if len(s.tasks) >= 128 {
			s.mu.Unlock()
			return nil, public(contract.ErrLimit)
		}
		root := s.taskContextLocked(v.Document.Task)
		s.mu.Unlock()
		return root, nil
	}
	return nil, public(contract.ErrConflict)
}

// The caller holds mu. A delayed authority read cannot replace a newer root.
func (s *TaskService) taskContextLocked(task contract.Task) context.Context {
	if root, ok := s.tasks[task.ID]; ok {
		if root.revision > task.Revision {
			return root.ctx
		}
		if root.deadline.Equal(task.DeadlineAt) {
			root.revision = task.Revision
			s.tasks[task.ID] = root
			return root.ctx
		}
		root.cancel()
	}
	root, cancel := context.WithCancel(s.root)
	if !task.DeadlineAt.IsZero() {
		cancel()
		root, cancel = context.WithDeadline(s.root, task.DeadlineAt)
	}
	s.tasks[task.ID] = taskRoot{root, cancel, task.DeadlineAt, task.Revision}
	return root
}

func (s *TaskService) cancelTask(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.generation++
	if root, ok := s.tasks[id]; ok {
		root.cancel()
		delete(s.tasks, id)
	}
}

// Irreversible stop, completion or budget exhaustion retires the lane. Active
// releases retain its closed controller; deadline changes only cancel the root.
func (s *TaskService) retireTask(id string) {
	s.cancelTask(id)
	s.mu.Lock()
	defer s.mu.Unlock()
	if lane := s.lanes[id]; lane != nil {
		_ = lane.Close(context.Background())
		delete(s.lanes, id)
	}
}

func (s *TaskService) check(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return public(err)
	}
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return public(contract.ErrClosed)
	}
	if err := s.owner(ctx); err != nil {
		return &safeError{cause: errors.Join(contract.ErrOwnership, err), message: "autopilot runtime ownership unavailable"}
	}
	return nil
}

func (s *TaskService) Get(ctx context.Context, id string) (*contract.View, error) {
	ctx, finish, err := s.beginObservation(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	if !validID(id) {
		return nil, public(contract.ErrInvalid)
	}
	if err := s.checkObservation(ctx); err != nil {
		return nil, err
	}
	v, err := s.store.Get(ctx, id)
	return v, public(err)
}

func (s *TaskService) List(ctx context.Context, limit, offset int) ([]contract.Task, error) {
	ctx, finish, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	if limit < 1 || limit > 50 || offset < 0 || offset > 1000000 {
		return nil, public(contract.ErrInvalid)
	}
	if err := s.check(ctx); err != nil {
		return nil, err
	}
	v, err := s.store.List(ctx, limit, offset)
	return v, public(err)
}

type Command struct {
	TaskID           string
	Key              string
	ExpectedRevision int64
	workspaceKey     string
}

type CreateRequest struct {
	Key          string
	Goal         string
	BackendID    string
	Limits       contract.Limits
	PlanningMode contract.PlanningMode
}

func (s *TaskService) Create(ctx context.Context, req CreateRequest) (contract.Receipt, error) {
	ctx, finish, err := s.begin(ctx)
	if err != nil {
		return contract.Receipt{}, err
	}
	defer finish()
	if err := s.check(ctx); err != nil {
		return contract.Receipt{}, err
	}
	req.Goal = strings.TrimSpace(req.Goal)
	req.BackendID = strings.TrimSpace(req.BackendID)
	if req.Limits == (contract.Limits{}) {
		req.Limits = contract.DefaultLimits()
	}
	if !bounded(req.Goal, 4096) || !bounded(req.BackendID, 128) || !validKey(req.Key) || !validLimits(req.Limits) || !req.PlanningMode.Valid() {
		return contract.Receipt{}, public(contract.ErrInvalid)
	}
	id, now := uuid.NewString(), time.Now().UTC()
	doc := contract.Document{
		Task:  contract.Task{ID: id, Goal: req.Goal, GoalVersion: 1, BackendID: req.BackendID, State: contract.Planning, Revision: 1, Epoch: s.epoch, Limits: req.Limits, CreatedAt: now, UpdatedAt: now, PlanningMode: req.PlanningMode},
		Steps: map[string]contract.Step{}, Delegations: map[string]contract.Delegation{}, Actions: map[string]contract.Action{}, Resources: map[string]contract.Resource{}, Receipts: map[string]contract.Receipt{},
	}
	receipt := identity("", req.Key, "create", struct {
		Goal, BackendID string
		Limits          contract.Limits
		PlanningMode    contract.PlanningMode `json:"PlanningMode,omitempty"`
	}{req.Goal, req.BackendID, req.Limits, req.PlanningMode})
	receipt.TaskID, receipt.EntityID, receipt.Revision, receipt.Seq = id, id, 1, 1
	doc.LastSeq = 1
	doc.Events = []contract.Event{{Seq: 1, Revision: 1, Kind: "task_created", EntityID: id, At: now}}
	doc.Receipts[receipt.KeyHash] = receipt
	out, err := s.store.Save(ctx, contract.Write{Document: doc, Receipt: receipt, Create: true})
	return out, public(err)
}

type change func(*contract.Document) (entityID string, err error)

func (s *TaskService) mutate(ctx context.Context, cmd Command, kind string, semantics any, control bool, fn change) (contract.Receipt, error) {
	return s.mutateWithSave(ctx, cmd, kind, semantics, control, fn, s.store.Save)
}

// mutateWithSave preserves the command/CAS rules while allowing a narrow store
// capability to commit an associated ledger and the task links atomically.
func (s *TaskService) mutateWithSave(ctx context.Context, cmd Command, kind string, semantics any, control bool, fn change, save func(context.Context, contract.Write) (contract.Receipt, error)) (contract.Receipt, error) {
	begin, check := s.begin, s.check
	if control {
		begin, check = s.beginObservation, s.checkObservation
	}
	ctx, finish, err := begin(ctx)
	if err != nil {
		return contract.Receipt{}, err
	}
	defer finish()
	if err := check(ctx); err != nil {
		return contract.Receipt{}, err
	}
	if !validID(cmd.TaskID) || !validKey(cmd.Key) || cmd.ExpectedRevision < 1 {
		return contract.Receipt{}, public(contract.ErrInvalid)
	}
	v, err := s.store.Get(ctx, cmd.TaskID)
	if err != nil {
		return contract.Receipt{}, public(err)
	}
	doc := &v.Document
	r := identity(cmd.TaskID, cmd.Key, kind, semantics)
	// Observe the first receipt before testing stale revisions or terminal state.
	if old, ok := doc.Receipts[r.KeyHash]; ok {
		if old.Fingerprint != r.Fingerprint || old.Kind != r.Kind {
			return contract.Receipt{}, public(contract.ErrConflict)
		}
		return old, nil
	}
	if !control && (s.fuzzerTaskUncertain(cmd.TaskID) || s.trafficTaskUncertain(cmd.TaskID)) {
		return contract.Receipt{}, public(contract.ErrInterrupted)
	}
	if !control && doc.ReportSeal != nil {
		return contract.Receipt{}, public(contract.ErrConflict)
	}
	if doc.Task.Revision != cmd.ExpectedRevision || doc.Task.Epoch != s.epoch {
		return contract.Receipt{}, public(contract.ErrConflict)
	}
	if !control && (v.StopRequested || doc.Task.State.Terminal() || doc.Task.State == contract.Stopping) {
		return contract.Receipt{}, public(contract.ErrStopped)
	}
	if !control && s.budgets != nil {
		budget, err := s.budgets.GetBudget(ctx, cmd.TaskID)
		if err != nil {
			return contract.Receipt{}, public(err)
		}
		if budget.Exhausted {
			return contract.Receipt{}, public(contract.ErrBudget)
		}
	}
	if v.StopRequested && !doc.Task.State.Terminal() {
		doc.Task.State = contract.Stopping
	}
	if len(doc.Receipts) >= contract.MaxReceipts || !control && ordinaryReceipts(doc) >= contract.MaxOrdinaryReceipts {
		return contract.Receipt{}, public(contract.ErrLimit)
	}
	entity, err := fn(doc)
	if err != nil {
		return contract.Receipt{}, public(err)
	}
	// New facts require a fresh reporting decision; reads and accounting do not.
	if doc.ReportPendingFactsSHA256 != "" && doc.ReportPendingFactsSHA256 != reportFactsSHA(*doc) {
		doc.ReportPendingFactsSHA256 = ""
	}
	doc.Task.Revision++
	doc.Task.UpdatedAt = time.Now().UTC()
	doc.LastSeq++
	r.TaskID, r.EntityID, r.Revision, r.Seq = cmd.TaskID, entity, doc.Task.Revision, doc.LastSeq
	doc.Receipts[r.KeyHash] = r
	if cmd.workspaceKey != "" {
		checkpointWorkspaceCommand(doc, r, cmd.workspaceKey)
	}
	if retainedMessageSlots(doc) > contract.MaxMessages {
		return contract.Receipt{}, public(contract.ErrLimit)
	}
	if len(doc.Receipts)+pendingReceipts(doc) > contract.MaxReceipts {
		return contract.Receipt{}, public(contract.ErrLimit)
	}
	doc.Events = append(doc.Events, contract.Event{Seq: doc.LastSeq, Revision: doc.Task.Revision, Kind: kind, EntityID: entity, At: doc.Task.UpdatedAt})
	if len(doc.Events) > contract.MaxEvents {
		doc.Events = doc.Events[len(doc.Events)-contract.MaxEvents:]
	}
	encoded, err := json.Marshal(doc)
	limit := contract.MaxDocumentBytes - (256 << 10)
	if control && controlKind(kind) {
		limit = contract.MaxDocumentBytes
	}
	if err != nil || len(encoded) > limit {
		return contract.Receipt{}, public(contract.ErrLimit)
	}
	out, err := save(ctx, contract.Write{Document: *doc, ExpectedRevision: cmd.ExpectedRevision, Receipt: r, AllowStopped: control, Control: control && controlKind(kind)})
	return out, public(err)
}

func ordinaryReceipts(doc *contract.Document) int {
	n := 0
	for _, r := range doc.Receipts {
		if !controlKind(r.Kind) {
			n++
		}
	}
	return n
}

// Accepted actions reserve identity and future observation/settlement space
// before an execution adapter may perform their effect. Each action can link
// at most an operation and its resulting execution resource.
func pendingReceipts(doc *contract.Document) int {
	n := 0
	if !doc.Task.State.Terminal() {
		n = 2 + unansweredQuestions(doc)
	} // Stop, final task receipt, and admitted answers.
	// Starting execution prepays one durable transition into reporting.
	if !doc.Task.State.Terminal() && doc.Task.State != contract.Stopping && !doc.Task.StartedAt.IsZero() && doc.ReportSeal == nil && doc.ReportPendingFactsSHA256 == "" {
		n++
	}
	for _, d := range doc.Delegations {
		if d.Status == "running" {
			n += 9 // completion and up to eight already-admitted questions' answers.
		}
	}
	for _, turn := range doc.PlannerTurns {
		if turn.Status == "running" {
			n++
			for _, decision := range turn.Decisions {
				if !decision.Acknowledged {
					n++
				}
			}
		}
	}
	for _, step := range doc.FuzzerSteps {
		if step.ObservationPending {
			n++
			if !step.ObservedStarted {
				n++
			}
		}
	}
	for _, action := range doc.Actions {
		if terminalAction(action.Status) {
			continue
		}
		n++
		if action.Kind == "campaign_start" {
			n += 3
		}
		if action.Kind == "reproduce" {
			n += 3 // Metadata claim, cancellation request and atomic completion.
		}
		attached := 0
		for _, resource := range doc.Resources {
			if resource.ActionID == action.ID {
				attached++
			}
		}
		if attached < 2 {
			n += (2 - attached) * 2
		}
	}
	for _, resource := range doc.Resources {
		if !terminalResource(resource.Status) {
			n++
		}
	}
	return n
}

func (s *TaskService) fuzzerTaskUncertain(taskID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, run := range s.fuzzerRuns {
		if run.uncertain && strings.HasPrefix(key, taskID+"/") {
			return true
		}
	}
	return false
}

func retainedMessageSlots(doc *contract.Document) int {
	n := len(doc.Messages) + unansweredQuestions(doc)
	for _, d := range doc.Delegations {
		if d.Status == "running" {
			n += 16
		}
	}
	return n
}

func controlKind(kind string) bool {
	switch kind {
	case "task_stopped", "task_finalized", "delegation_completed", "action_settled", "resource_settled", "resource_attached", "question_answered", "planner_completed", "planner_messages_acknowledged", "fuzzer_observation_updated", "reproduction_cancelled", "reproduction_completed", "report_sealed", "report_requested":
		return true
	}
	return false
}

func identity(task, key, kind string, semantics any) contract.Receipt {
	keyDigest := sha256.Sum256([]byte(task + "\x00" + key))
	data, _ := json.Marshal(struct {
		Kind  string
		Input any
	}{kind, semantics})
	if normalized, err := canonicalJSON(data); err == nil {
		data = normalized
	}
	fingerprint := sha256.Sum256(data)
	return contract.Receipt{KeyHash: hex.EncodeToString(keyDigest[:]), Fingerprint: hex.EncodeToString(fingerprint[:]), Kind: kind}
}

func validID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id
}
func validKey(key string) bool { return bounded(key, 128) }
func bounded(v string, limit int) bool {
	return utf8.ValidString(v) && len(v) <= limit && strings.TrimSpace(v) != ""
}
func validLimits(l contract.Limits) bool {
	return l.DurationSeconds > 0 && l.DurationSeconds <= 86400 && l.TargetAttempts > 0 && l.TargetAttempts <= 1000000 && l.Rate > 0 && l.Rate <= 1000 && l.Concurrency > 0 && l.Concurrency <= 64 && l.ModelCalls > 0 && l.ModelCalls <= 1000 && l.Tokens > 0 && l.Tokens <= 10000000 && l.ChildLaunches > 0 && l.ChildLaunches <= 12 && l.Replans >= 0 && l.Replans <= 3
}

type safeError struct {
	cause   error
	message string
}

func (e *safeError) Error() string { return e.message }
func (e *safeError) Unwrap() error { return e.cause }
func public(err error) error {
	if err == nil {
		return nil
	}
	var safe *safeError
	if errors.As(err, &safe) {
		return err
	}
	message := "autopilot operation could not be completed"
	for _, known := range []error{contract.ErrExecutionInputsUnavailable, contract.ErrNotFound, contract.ErrConflict, contract.ErrInvalid, contract.ErrStopped, contract.ErrClosed, contract.ErrLimit, contract.ErrBudget, contract.ErrPermission, contract.ErrRoleResult, contract.ErrRoleUnavailable, contract.ErrInterrupted, contract.ErrOwnership, context.Canceled, context.DeadlineExceeded} {
		if errors.Is(err, known) {
			message = known.Error()
			break
		}
	}
	return &safeError{cause: err, message: message}
}
