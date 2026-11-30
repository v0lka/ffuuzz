package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
)

// WorkspaceImport retains the exact requested inventory identity across lost
// acknowledgements. Its implementation reads only explicitly selected records.
type WorkspaceImport func(context.Context, string, string, string, []string, time.Time) (string, error)

// Workspace is the user application boundary. Observing it never dispatches
// work. Only explicit commands can create a Planner interaction or target work.
type Workspace struct {
	service      *TaskService
	planner      *Planner
	reports      ReportCapturePorts
	importInputs WorkspaceImport
	runnerMu     sync.Mutex
	runners      map[string]*workspaceRun
	instanceID   string
	executionSeq int64
	failures     map[string]workspaceFailure
}

func NewWorkspace(service *TaskService, planner *Planner, importer WorkspaceImport, reports ReportCapturePorts) (*Workspace, error) {
	if service == nil || planner == nil || planner.service != service || importer == nil || reports.Run == nil || reports.Findings == nil || reports.Finding == nil {
		return nil, public(contract.ErrInvalid)
	}
	return &Workspace{service: service, planner: planner, importInputs: importer, reports: reports, runners: map[string]*workspaceRun{}, instanceID: uuid.NewString()}, nil
}

func workspaceTask(t contract.Task) contract.AutopilotTask {
	return contract.AutopilotTask{ID: t.ID, Goal: t.Goal, GoalVersion: t.GoalVersion, BackendID: t.BackendID, State: t.State, Revision: t.Revision, PlanVersion: t.PlanVersion, InputRefs: append([]string{}, t.InputRefs...), ConstraintsRef: t.ConstraintsRef, ApprovedConstraintsRef: t.ApprovedConstraintsRef, Limits: t.Limits, Usage: t.Usage, CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, StartedAt: t.StartedAt, DeadlineAt: t.DeadlineAt, ReportRef: t.ReportRef, PlanningMode: t.PlanningMode}
}
func workspaceStep(s contract.Step) contract.AutopilotStep {
	return contract.AutopilotStep{ID: s.ID, Role: s.Role, Objective: s.Objective, DependsOn: append([]string{}, s.DependsOn...), Required: s.Required, Status: s.Status}
}
func workspaceTurn(t contract.PlannerTurn) contract.AutopilotTurn {
	return contract.AutopilotTurn{ID: t.ID, Status: t.Status, Reply: t.Reply, Failure: t.Failure, StartedAt: t.StartedAt, FinishedAt: t.FinishedAt}
}
func workspaceReceipt(r contract.Receipt) contract.AutopilotCommandResult {
	if r.TaskID == "" {
		return contract.AutopilotCommandResult{}
	}
	return contract.AutopilotCommandResult{Accepted: true, Journaled: true, Receipt: &contract.AutopilotReceipt{TaskID: r.TaskID, Kind: r.Kind, EntityID: r.EntityID, Revision: r.Revision, Seq: r.Seq}}
}

func (w *Workspace) List(ctx context.Context, limit, offset int) ([]contract.AutopilotTask, error) {
	tasks, err := w.service.List(ctx, limit, offset)
	if err != nil {
		return nil, err
	}
	out := make([]contract.AutopilotTask, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, workspaceTask(t))
	}
	return out, nil
}
func (w *Workspace) Get(ctx context.Context, id string) (*contract.AutopilotSnapshot, error) {
	v, err := w.service.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	return w.project(ctx, v)
}
func (w *Workspace) project(ctx context.Context, v *contract.View) (*contract.AutopilotSnapshot, error) {
	d := v.Document
	s := &contract.AutopilotSnapshot{Task: workspaceTask(d.Task), Watermark: d.LastSeq, BudgetRevision: v.BudgetRevision, StopRequested: v.StopRequested, Plans: []contract.AutopilotPlan{}, Steps: []contract.AutopilotStep{}, Delegations: []contract.AutopilotDelegation{}, Resources: []contract.Resource{}, Messages: append([]contract.Message{}, d.Messages...), Turns: []contract.AutopilotTurn{}, Events: append([]contract.Event{}, d.Events...), AttemptRefs: []string{}}
	for _, p := range d.Plans {
		plan := contract.AutopilotPlan{Version: p.Version, ConstraintsRef: p.ConstraintsRef, Steps: []contract.AutopilotStep{}}
		for _, step := range p.Steps {
			plan.Steps = append(plan.Steps, workspaceStep(step))
		}
		s.Plans = append(s.Plans, plan)
	}
	for _, step := range d.Steps {
		projected := workspaceStep(step)
		if next, ok := continuationSuccessor(&d, step.ID); ok {
			projected.ContinuedByStepID = next
		}
		projected.Continuation = w.continuationOption(&d, step.ID, v.StopRequested)
		s.Steps = append(s.Steps, projected)
	}
	for _, a := range d.Delegations {
		s.Delegations = append(s.Delegations, contract.AutopilotDelegation{ID: a.ID, StepID: a.StepID, PlanVersion: a.PlanVersion, Status: a.Status, Result: a.Result, Failure: a.Failure, CleanupPending: a.CleanupPending})
	}
	for _, r := range d.Resources {
		s.Resources = append(s.Resources, r)
		if r.Kind == "reproduction" {
			s.AttemptRefs = append(s.AttemptRefs, r.ResourceID)
		}
	}
	for _, t := range d.PlannerTurns {
		s.Turns = append(s.Turns, workspaceTurn(t))
	}
	sort.Slice(s.Steps, func(i, j int) bool { return s.Steps[i].ID < s.Steps[j].ID })
	sort.Slice(s.Delegations, func(i, j int) bool { return s.Delegations[i].ID < s.Delegations[j].ID })
	sort.Slice(s.Resources, func(i, j int) bool { return s.Resources[i].ID < s.Resources[j].ID })
	sort.Slice(s.Turns, func(i, j int) bool {
		if s.Turns[i].StartedAt.Equal(s.Turns[j].StartedAt) {
			return s.Turns[i].ID < s.Turns[j].ID
		}
		return s.Turns[i].StartedAt.Before(s.Turns[j].StartedAt)
	})
	sort.Strings(s.AttemptRefs)
	s.Execution = w.executionSnapshot(v)
	ref := d.Task.ApprovedConstraintsRef
	if ref == "" {
		ref = d.Task.ConstraintsRef
	}
	if ref != "" {
		p, err := w.service.GetSnapshot(ctx, d.Task.ID, ref)
		if err != nil && !errors.Is(err, contract.ErrNotFound) {
			return nil, err
		}
		if err == nil && p.Kind == "constraints" && p.Available {
			var raw struct {
				Targets     []contract.AutopilotTarget     `json:"targets"`
				Credentials []contract.AutopilotCredential `json:"credentials"`
				Redirects   string                         `json:"redirects"`
			}
			parsed, e := policy.Parse(p.Content)
			if e != nil || json.Unmarshal(p.Content, &raw) != nil {
				return nil, public(contract.ErrInvalid)
			}
			s.Scope = &contract.AutopilotScope{Targets: raw.Targets, Credentials: raw.Credentials, Redirects: raw.Redirects, AllowFuzzing: parsed.AllowsTool("fuzzer", "start_campaign"), AllowReproduction: parsed.AllowsTool("triage", "reproduce_finding")}
		}
	}
	return s, nil
}
func (w *Workspace) Observe(ctx context.Context, id string, after int64) (*contract.AutopilotObservation, error) {
	if after < 0 {
		return nil, public(contract.ErrInvalid)
	}
	v, err := w.service.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	snapshot, err := w.project(ctx, v)
	if err != nil {
		return nil, err
	}
	d := v.Document
	o := &contract.AutopilotObservation{Snapshot: *snapshot, Watermark: d.LastSeq, Events: []contract.Event{}}
	if after > d.LastSeq || len(d.Events) > 0 && after < d.Events[0].Seq-1 {
		o.Reset = true
		return o, nil
	}
	for _, event := range d.Events {
		if event.Seq > after {
			o.Events = append(o.Events, event)
		}
	}
	return o, nil
}

func (w *Workspace) Create(ctx context.Context, key string, req contract.AutopilotCreateRequest) (contract.AutopilotCommandResult, error) {
	// Metadata admission must remain idempotent even after a restart disabled
	// its saved model. The fixed selected backend is resolved at execution.
	r, err := w.service.Create(ctx, CreateRequest{Key: key, Goal: req.Goal, BackendID: req.BackendID, Limits: req.Limits, PlanningMode: req.PlanningMode})
	return workspaceReceipt(r), err
}

// Configuration identity includes semantics, but not the optimistic revision.
// An altered retry conflicts with the first command receipt, while a genuine
// retry can observe its original inventory without rereading mutable traffic.
func (w *Workspace) Configure(ctx context.Context, id, key string, req contract.AutopilotConfigureRequest) (contract.AutopilotCommandResult, error) {
	if !validID(id) || !validKey(key) || req.ExpectedRevision < 1 || len(req.RecordingIDs) == 0 || len(req.RecordingIDs) > contract.MaxReconRecordings {
		return contract.AutopilotCommandResult{}, public(contract.ErrInvalid)
	}
	seen := map[string]bool{}
	for _, recording := range req.RecordingIDs {
		if !validID(recording) || seen[recording] {
			return contract.AutopilotCommandResult{}, public(contract.ErrInvalid)
		}
		seen[recording] = true
	}
	raw, err := workspacePolicy(req.Scope)
	if err != nil {
		return contract.AutopilotCommandResult{}, public(err)
	}
	semantics, _ := json.Marshal(struct {
		Recordings []string
		Policy     json.RawMessage
	}{req.RecordingIDs, raw})
	namespace := uuid.MustParse(id)
	selection := uuid.NewSHA1(namespace, append([]byte("configuration/"+key+"/"), semantics...))
	constraints := uuid.NewSHA1(selection, []byte("constraints")).String()
	inventory := uuid.NewSHA1(selection, []byte("inventory")).String()
	cmd := Command{TaskID: id, Key: key, ExpectedRevision: req.ExpectedRevision}
	selectionReq := SelectInputsRequest{Command: cmd, InputRefs: []string{inventory}, ConstraintsRef: constraints}
	v, err := w.service.Get(ctx, id)
	if err != nil {
		return contract.AutopilotCommandResult{}, err
	}
	want := identity(id, key, "inputs_selected", struct {
		Refs        []string
		Constraints string
	}{selectionReq.InputRefs, constraints})
	if prior, ok := v.Document.Receipts[want.KeyHash]; ok {
		if prior.Fingerprint != want.Fingerprint {
			return contract.AutopilotCommandResult{}, public(contract.ErrConflict)
		}
		return workspaceReceipt(prior), nil
	}
	if v.Document.Task.Revision != req.ExpectedRevision || !v.Document.Task.StartedAt.IsZero() || v.StopRequested {
		return contract.AutopilotCommandResult{}, public(contract.ErrConflict)
	}
	expires, err := w.ensureConstraints(ctx, id, constraints, raw)
	if err != nil {
		return contract.AutopilotCommandResult{}, err
	}
	ref, err := w.importInputs(ctx, id, inventory, constraints, append([]string{}, req.RecordingIDs...), expires)
	if err != nil {
		return contract.AutopilotCommandResult{}, public(err)
	}
	if ref != inventory {
		return contract.AutopilotCommandResult{}, public(contract.ErrConflict)
	}
	r, err := w.service.SelectInputs(ctx, selectionReq)
	return workspaceReceipt(r), err
}
func workspacePolicy(scope contract.AutopilotScope) ([]byte, error) {
	tools := map[string][]string{}
	for _, role := range []string{"planner", "recon", "fuzzer", "triage", "reporter"} {
		tools[role] = []string{}
		for _, tool := range policy.ToolNames(role) {
			if !scope.AllowFuzzing && (tool == "create_campaign" || tool == "start_campaign") || !scope.AllowReproduction && tool == "reproduce_finding" {
				continue
			}
			tools[role] = append(tools[role], tool)
		}
	}
	data, err := json.Marshal(struct {
		SchemaVersion int                            `json:"schema_version"`
		Targets       []contract.AutopilotTarget     `json:"targets"`
		Credentials   []contract.AutopilotCredential `json:"credentials"`
		Tools         map[string][]string            `json:"tools"`
		Redirects     string                         `json:"redirects"`
	}{1, scope.Targets, scope.Credentials, tools, scope.Redirects})
	if err != nil {
		return nil, contract.ErrInvalid
	}
	p, err := policy.Parse(data)
	if err != nil {
		return nil, contract.ErrInvalid
	}
	return p.CanonicalJSON(), nil
}
func (w *Workspace) ensureConstraints(ctx context.Context, id, ref string, raw []byte) (time.Time, error) {
	snapshot, err := w.service.GetSnapshot(ctx, id, ref)
	if err == nil {
		if snapshot.Kind != "constraints" || string(snapshot.Content) != string(raw) || !snapshot.Available || !snapshot.ExpiresAt.After(time.Now()) {
			return time.Time{}, public(contract.ErrConflict)
		}
		return snapshot.ExpiresAt, nil
	}
	if !errors.Is(err, contract.ErrNotFound) {
		return time.Time{}, err
	}
	// The first immutable policy fixes this command's retention cutoff. A retry
	// reuses it; a new configuration of an older planning task gets fresh inputs.
	expires := time.Now().Add(24 * time.Hour)
	err = w.service.PutSnapshot(ctx, contract.Snapshot{ID: ref, TaskID: id, Kind: "constraints", Content: raw, ExpiresAt: expires})
	if err != nil {
		return time.Time{}, err
	}
	// Concurrent identical commands must use the winner's original cutoff.
	snapshot, err = w.service.GetSnapshot(ctx, id, ref)
	if err != nil {
		return time.Time{}, err
	}
	return snapshot.ExpiresAt, nil
}
func (w *Workspace) Start(ctx context.Context, id, key string, req contract.AutopilotStartRequest) (contract.AutopilotCommandResult, error) {
	r, err := w.service.Start(ctx, StartRequest{Command: Command{TaskID: id, Key: key, ExpectedRevision: req.ExpectedRevision, workspaceKey: workspaceCommandKey(id, "start/"+key)}, PlanVersion: req.PlanVersion, ConstraintsRef: req.ConstraintsRef})
	if err != nil {
		return contract.AutopilotCommandResult{}, err
	}
	if err := w.kick(id, "start/"+key); err != nil {
		// Acceptance is already durable. A scheduling failure must retain the
		// same command identity for observation/retry, never imply rejection.
		return workspaceReceipt(r), public(contract.ErrInterrupted)
	}
	return workspaceReceipt(r), nil
}
func (w *Workspace) Stop(ctx context.Context, id, key string) (contract.AutopilotCommandResult, error) {
	r, err := w.service.Stop(ctx, Command{TaskID: id, Key: key})
	if err != nil {
		return contract.AutopilotCommandResult{}, err
	}
	out := workspaceReceipt(r.Receipt)
	out.Accepted = r.Accepted
	out.Journaled = r.Journaled
	if !r.Journaled {
		out.Receipt = nil
	}
	if r.Accepted {
		if err := w.kick(id, "stop/"+key); err != nil {
			return out, public(contract.ErrInterrupted)
		}
	}
	return out, nil
}
func (w *Workspace) Message(ctx context.Context, id, key string, req contract.AutopilotMessageRequest) (contract.AutopilotCommandResult, error) {
	r, err := w.service.AddMessage(ctx, MessageRequest{Command: Command{TaskID: id, Key: key, ExpectedRevision: req.ExpectedRevision, workspaceKey: workspaceCommandKey(id, "message/"+key)}, Text: req.Text})
	if err != nil {
		return contract.AutopilotCommandResult{}, err
	}
	if err := w.wakeMessage(ctx, id, r.EntityID, "message/"+key); err != nil {
		return workspaceReceipt(r), public(contract.ErrInterrupted)
	}
	return workspaceReceipt(r), nil
}
func (w *Workspace) Answer(ctx context.Context, id, key string, req contract.AutopilotAnswerRequest) (contract.AutopilotCommandResult, error) {
	r, err := w.service.AnswerQuestion(ctx, AnswerRequest{Command: Command{TaskID: id, Key: key, ExpectedRevision: req.ExpectedRevision, workspaceKey: workspaceCommandKey(id, "answer/"+key)}, QuestionID: req.QuestionID, Text: req.Text})
	if err != nil {
		return contract.AutopilotCommandResult{}, err
	}
	view, readErr := w.service.Get(ctx, id)
	if readErr != nil {
		return workspaceReceipt(r), public(contract.ErrInterrupted)
	}
	if pendingRequiredContinuation(&view.Document) {
		return workspaceReceipt(r), nil
	}
	if err := w.wakeMessage(ctx, id, r.EntityID, "answer/"+key); err != nil {
		return workspaceReceipt(r), public(contract.ErrInterrupted)
	}
	return workspaceReceipt(r), nil
}

func (w *Workspace) Continue(ctx context.Context, id, stepID, key string, req contract.AutopilotContinueRequest) (contract.AutopilotCommandResult, error) {
	r, err := w.service.ContinueStep(ctx, ContinueStepRequest{Command: Command{TaskID: id, Key: key, ExpectedRevision: req.ExpectedRevision, workspaceKey: workspaceCommandKey(id, "continue/"+key)}, StepID: stepID, DelegationID: req.DelegationID, AnswerIDs: req.AnswerIDs, AcknowledgePreviousEffects: req.AcknowledgePreviousEffects})
	if err != nil {
		return contract.AutopilotCommandResult{}, err
	}
	view, err := w.service.Get(ctx, id)
	if err != nil {
		return workspaceReceipt(r), public(contract.ErrInterrupted)
	}
	for _, c := range view.Document.Continuations {
		if c.StepID == stepID && c.DelegationID == req.DelegationID && c.Seq == r.Seq {
			if err := w.kick(id, "continue/"+key); err != nil {
				return workspaceReceipt(r), public(contract.ErrInterrupted)
			}
			break
		}
	}
	return workspaceReceipt(r), nil
}

func (w *Workspace) wakeMessage(ctx context.Context, id, messageID, key string) error {
	view, err := w.service.Get(ctx, id)
	if err == nil {
		for _, message := range view.Document.Messages {
			if message.ID == messageID && message.Applied {
				return nil
			}
		}
	}
	return w.kick(id, key)
}
func (w *Workspace) Report(ctx context.Context, task, report string) (*contract.TaskReport, error) {
	return w.service.GetTaskReport(ctx, task, report)
}
func (w *Workspace) Manifest(ctx context.Context, task, report string, limit, offset int) ([]contract.ReportFinding, int, error) {
	return w.service.TaskReportManifest(ctx, task, report, limit, offset)
}
func (w *Workspace) Export(ctx context.Context, task, report string) ([]byte, error) {
	return w.service.ExportTaskReport(ctx, task, report, 8<<20)
}
func (w *Workspace) Attempt(ctx context.Context, task, id string) (*contract.ReportAttempt, error) {
	a, err := w.service.GetReproductionAttempt(ctx, task, id)
	if err != nil {
		return nil, err
	}
	identity := contract.ReportIdentity{Ref: a.Source.SnapshotID, Kind: "triage_evidence", SHA256: a.Source.SnapshotSHA256}
	source, err := w.service.GetSnapshot(ctx, task, a.Source.SnapshotID)
	if err != nil && !errors.Is(err, contract.ErrNotFound) {
		return nil, err
	}
	if err == nil {
		identity.Available = source.Kind == "triage_evidence" && source.SHA256 == identity.SHA256 && source.Available && source.ExpiresAt.After(time.Now())
	}
	return &contract.ReportAttempt{Ref: a.ID, StepRef: a.Owner.StepID, DelegationRef: a.Owner.DelegationID, FindingRef: a.Source.FindingID, RunRef: a.Source.OccurrenceRunID, EvidenceRef: a.Source.EvidenceID, SourceSnapshot: identity, State: a.State, Result: copyExecutedAttemptResult(a.Result)}, nil
}
