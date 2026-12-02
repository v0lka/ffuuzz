package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/jmoiron/sqlx"
)

var _ contract.BudgetStore = (*AutopilotStore)(nil)

type autopilotBudgetState struct {
	Revision         int64 `json:"revision"`
	TargetAttempts   int64 `json:"target_attempts"`
	ModelCalls       int64 `json:"model_calls"`
	InputTokens      int64 `json:"input_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	PreStartCalls    int64 `json:"pre_start_calls"`
	EstimatedPermits int64 `json:"estimated_permits"`
	Exhausted        bool  `json:"exhausted"`
}

type autopilotBudgetPermit struct {
	Permit      contract.BudgetPermit `json:"permit"`
	Fingerprint string                `json:"fingerprint"`
	Settlement  string                `json:"settlement,omitempty"`
}

func budgetFingerprint(value any) string {
	data, _ := json.Marshal(value)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func budgetRequestFingerprint(in contract.BudgetRequest) string {
	// Epoch is an execution fence, not the identity of an already admitted send.
	in.Epoch = ""
	in.TaskRevision = 0
	return budgetFingerprint(in)
}

func budgetSettlementFingerprint(in contract.BudgetSettlement) string {
	in.Epoch = ""
	return budgetFingerprint(in)
}

func budgetRequestValid(in contract.BudgetRequest) bool {
	return autopilotID(in.ID) && autopilotID(in.TaskID) && in.TaskRevision > 0 && len(in.Epoch) > 0 && len(in.Epoch) <= 128 &&
		(in.Kind == "target" || in.Kind == "model") && (in.PolicyRef == "" || autopilotID(in.PolicyRef)) &&
		len(in.BackendID) <= 128 && (in.ResourceID == "" || autopilotID(in.ResourceID)) &&
		(in.ClaimID == "" || in.Kind == "target" && autopilotID(in.ClaimID)) &&
		in.InputTokens >= 0 && in.InputTokens <= 10_000_000 && in.OutputTokens >= 0 && in.OutputTokens <= 10_000_000 &&
		(in.Kind != "target" || (in.InputTokens == 0 && in.OutputTokens == 0 && in.BackendID == "" && in.ResourceID != "")) &&
		(in.Kind != "model" || (in.BackendID != "" && in.ResourceID == "" && in.OutputTokens > 0))
}

func readBudgetPermit(ctx context.Context, q sqlx.QueryerContext, task, id string) (*autopilotBudgetPermit, error) {
	var raw []byte
	err := q.QueryRowxContext(ctx, `SELECT document FROM autopilot_budget_permits WHERE id=$1 AND task_id=$2`, id, task).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, contract.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var p autopilotBudgetPermit
	if err = json.Unmarshal(raw, &p); err != nil {
		return nil, err
	}
	return &p, nil
}

func readBudgetState(ctx context.Context, q sqlx.QueryerContext, task string) (autopilotBudgetState, error) {
	var raw []byte
	err := q.QueryRowxContext(ctx, `SELECT document FROM autopilot_budget_state WHERE task_id=$1`, task).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return autopilotBudgetState{}, nil
	}
	if err != nil {
		return autopilotBudgetState{}, err
	}
	var state autopilotBudgetState
	err = json.Unmarshal(raw, &state)
	return state, err
}

func writeBudgetState(ctx context.Context, tx *sqlx.Tx, task string, state autopilotBudgetState) error {
	// Callers hold the task lock. Version only this small ledger in the same
	// transaction as the permit; task commands and their event cursor stay put.
	if state.Revision < 0 || state.Revision == math.MaxInt64 {
		return contract.ErrLimit
	}
	state.Revision++
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO autopilot_budget_state(task_id,document) VALUES($1,$2::jsonb)
 ON CONFLICT(task_id) DO UPDATE SET document=EXCLUDED.document`, task, raw)
	return err
}

func budgetStateView(state autopilotBudgetState) contract.BudgetView {
	return contract.BudgetView{Usage: contract.Usage{TargetAttempts: state.TargetAttempts, ModelCalls: state.ModelCalls, InputTokens: state.InputTokens, OutputTokens: state.OutputTokens}, PreStartCalls: state.PreStartCalls, Estimated: state.EstimatedPermits > 0, Exhausted: state.Exhausted}
}

func haltAutopilotBudget(ctx context.Context, tx *sqlx.Tx, task string, state autopilotBudgetState) (contract.BudgetPermit, error) {
	if state.Exhausted {
		return contract.BudgetPermit{}, contract.ErrBudget
	}
	state.Exhausted = true
	if err := writeBudgetState(ctx, tx, task, state); err != nil {
		return contract.BudgetPermit{}, err
	}
	if err := tx.Commit(); err != nil {
		return contract.BudgetPermit{}, err
	}
	return contract.BudgetPermit{}, contract.ErrBudget
}

func mergeBudgetUsage(task *contract.Task, state autopilotBudgetState) {
	task.Usage.TargetAttempts = state.TargetAttempts
	task.Usage.ModelCalls = state.ModelCalls
	task.Usage.InputTokens = state.InputTokens
	task.Usage.OutputTokens = state.OutputTokens
}

func (s *AutopilotStore) GetBudget(ctx context.Context, task string) (_ contract.BudgetView, storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	if !autopilotID(task) {
		return contract.BudgetView{}, contract.ErrInvalid
	}
	var raw []byte
	var outstanding int64
	err := s.db.QueryRowContext(ctx, `SELECT COALESCE(b.document,'{}'::jsonb),
 (SELECT count(*) FROM autopilot_budget_permits p WHERE p.task_id=t.id AND p.document->'permit'->>'Status' IN ('reserved','unknown'))
 FROM autopilot_tasks t LEFT JOIN autopilot_budget_state b ON b.task_id=t.id WHERE t.id=$1`, task).Scan(&raw, &outstanding)
	if errors.Is(err, sql.ErrNoRows) {
		return contract.BudgetView{}, contract.ErrNotFound
	}
	if err != nil {
		return contract.BudgetView{}, err
	}
	var state autopilotBudgetState
	if err = json.Unmarshal(raw, &state); err != nil {
		return contract.BudgetView{}, err
	}
	view := budgetStateView(state)
	view.Outstanding = outstanding
	return view, nil
}

func autopilotOutstandingBudget(ctx context.Context, q sqlx.QueryerContext, task string) (bool, error) {
	var outstanding bool
	err := q.QueryRowxContext(ctx, `SELECT EXISTS(SELECT 1 FROM autopilot_budget_permits WHERE task_id=$1 AND document->'permit'->>'Status' IN ('reserved','unknown'))`, task).Scan(&outstanding)
	return outstanding, err
}

func validateBudgetAdmission(v *contract.View, in contract.BudgetRequest, now time.Time) error {
	task := v.Document.Task
	if task.Epoch != in.Epoch {
		return contract.ErrOwnership
	}
	if task.Revision != in.TaskRevision {
		return contract.ErrConflict
	}
	if v.Document.ReportSeal != nil {
		return contract.ErrStopped
	}
	if v.StopRequested || task.State.Terminal() || task.State == contract.Stopping {
		return contract.ErrStopped
	}
	if in.PolicyRef != task.ApprovedConstraintsRef {
		return contract.ErrConflict
	}
	if !task.StartedAt.IsZero() && !task.DeadlineAt.After(now) {
		return contract.ErrBudget
	}
	if in.Kind == "model" {
		if in.ClaimID != "" {
			return contract.ErrPermission
		}
		if in.BackendID != task.BackendID {
			return contract.ErrPermission
		}
		if task.State != contract.Planning && task.State != contract.Ready && task.State != contract.Running && task.State != contract.WaitingUser {
			return contract.ErrConflict
		}
		return nil
	}
	if task.StartedAt.IsZero() || task.ApprovedConstraintsRef == "" || task.State != contract.Running && task.State != contract.WaitingUser {
		return contract.ErrPermission
	}
	r, ok := v.Document.Resources[in.ResourceID]
	if !ok || r.Status != "reserved" && r.Status != "active" || r.Kind != "run" && r.Kind != "reproduction" {
		return contract.ErrPermission
	}
	if r.Kind == "run" && in.ClaimID != "" || r.Kind == "reproduction" && !autopilotID(in.ClaimID) {
		return contract.ErrPermission
	}
	a, ok := v.Document.Actions[r.ActionID]
	if !ok || a.Status != "accepted" && a.Status != "running" && a.Status != "completed" {
		return contract.ErrPermission
	}
	if _, ok = v.Document.Steps[a.StepID]; !ok {
		return contract.ErrPermission
	}
	for _, delegation := range v.Document.Delegations {
		if delegation.StepID == a.StepID {
			return nil
		}
	}
	return contract.ErrPermission
}

// A reproduction resource is not itself execution authority. The durable claim
// and its exact live owner must still match while the task/control locks are
// held, so cancellation, Stop and completion serialize with each new permit.
func validateReproductionBudgetAdmission(d contract.Document, in contract.BudgetRequest, attempt *contract.ReproductionAttempt) error {
	r, ok := d.Resources[in.ResourceID]
	if !ok || r.ID != in.ResourceID || r.Kind != "reproduction" || r.Status != "active" || attempt == nil {
		return contract.ErrPermission
	}
	o := attempt.Owner
	if attempt.ID != r.ResourceID || o.TaskID != in.TaskID || o.TaskID != d.Task.ID || attempt.Epoch != in.Epoch || attempt.Epoch != d.Task.Epoch || attempt.ClaimID != in.ClaimID || !autopilotID(in.ClaimID) || attempt.State != contract.AttemptRunning || o.PlanVersion != d.Task.PlanVersion || r.ActionID != o.ActionID || r.RunID != attempt.Source.OccurrenceRunID {
		return contract.ErrPermission
	}
	if attempt.CancelRequested {
		return contract.ErrStopped
	}
	a, ok := d.Actions[o.ActionID]
	if !ok || a.ID != o.ActionID || a.Kind != "reproduce" || a.Status != "running" || a.StepID != o.StepID || a.RequestKey != o.RequestKey {
		return contract.ErrPermission
	}
	step, ok := d.Steps[o.StepID]
	if !ok || step.ID != o.StepID || step.Role != "triage" || step.Status != "running" {
		return contract.ErrPermission
	}
	delegation, ok := d.Delegations[o.DelegationID]
	if !ok || delegation.ID != o.DelegationID || delegation.StepID != o.StepID || delegation.PlanVersion != o.PlanVersion || delegation.Epoch != attempt.Epoch || delegation.Status != "running" || delegation.Execution == nil || delegation.Execution.RoleID != "triage" {
		return contract.ErrPermission
	}
	return nil
}

func (s *AutopilotStore) ReserveBudget(ctx context.Context, in contract.BudgetRequest) (_ contract.BudgetPermit, storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	if !budgetRequestValid(in) {
		return contract.BudgetPermit{}, contract.ErrInvalid
	}
	fingerprint := budgetRequestFingerprint(in)
	if old, err := readBudgetPermit(ctx, s.db, in.TaskID, in.ID); err == nil {
		if old.Fingerprint != fingerprint {
			return contract.BudgetPermit{}, contract.ErrConflict
		}
		return old.Permit, nil
	} else if !errors.Is(err, contract.ErrNotFound) {
		return contract.BudgetPermit{}, err
	}
	tx, err := autopilotDataTx(ctx, s.db)
	if err != nil {
		return contract.BudgetPermit{}, err
	}
	defer func() { _ = tx.Rollback() }()
	v, err := autopilotLockTask(ctx, tx, in.TaskID)
	if err != nil {
		return contract.BudgetPermit{}, err
	}
	if old, err := readBudgetPermit(ctx, tx, in.TaskID, in.ID); err == nil {
		if old.Fingerprint != fingerprint {
			return contract.BudgetPermit{}, contract.ErrConflict
		}
		return old.Permit, nil
	} else if !errors.Is(err, contract.ErrNotFound) {
		return contract.BudgetPermit{}, err
	}
	state, err := readBudgetState(ctx, tx, in.TaskID)
	if err != nil {
		return contract.BudgetPermit{}, err
	}
	if err = validateBudgetAdmission(v, in, time.Now().UTC()); err != nil {
		if errors.Is(err, contract.ErrBudget) {
			return haltAutopilotBudget(ctx, tx, in.TaskID, state)
		}
		return contract.BudgetPermit{}, err
	}
	if in.Kind == "target" && v.Document.Resources[in.ResourceID].Kind == "reproduction" {
		attempt, err := readAutopilotAttempt(ctx, tx, in.TaskID, v.Document.Resources[in.ResourceID].ResourceID)
		if errors.Is(err, contract.ErrNotFound) {
			return contract.BudgetPermit{}, contract.ErrPermission
		}
		if err != nil {
			return contract.BudgetPermit{}, err
		}
		if err := validateReproductionBudgetAdmission(v.Document, in, attempt); err != nil {
			return contract.BudgetPermit{}, err
		}
	}
	if state.Exhausted {
		return contract.BudgetPermit{}, contract.ErrBudget
	}
	preStart := v.Document.Task.StartedAt.IsZero()
	limits := v.Document.Task.Limits
	if in.Kind == "target" {
		if state.TargetAttempts >= limits.TargetAttempts {
			return haltAutopilotBudget(ctx, tx, in.TaskID, state)
		}
		state.TargetAttempts++
	} else {
		if state.ModelCalls >= limits.ModelCalls || state.InputTokens+state.OutputTokens+in.InputTokens+in.OutputTokens > limits.Tokens {
			return haltAutopilotBudget(ctx, tx, in.TaskID, state)
		}
		if preStart && state.PreStartCalls >= 6 {
			return contract.BudgetPermit{}, contract.ErrBudget
		}
		state.ModelCalls++
		state.InputTokens += in.InputTokens
		state.OutputTokens += in.OutputTokens
		state.EstimatedPermits++
		if preStart {
			state.PreStartCalls++
		}
	}
	p := autopilotBudgetPermit{Permit: contract.BudgetPermit{ID: in.ID, TaskID: in.TaskID, Epoch: in.Epoch, Kind: in.Kind, InputTokens: in.InputTokens, OutputTokens: in.OutputTokens, PreStart: preStart, Status: "reserved", Estimated: in.Kind == "model"}, Fingerprint: fingerprint}
	raw, err := json.Marshal(p)
	if err != nil {
		return contract.BudgetPermit{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO autopilot_budget_permits(id,task_id,document) VALUES($1,$2,$3::jsonb)`, in.ID, in.TaskID, raw); err != nil {
		return contract.BudgetPermit{}, err
	}
	if err = writeBudgetState(ctx, tx, in.TaskID, state); err != nil {
		return contract.BudgetPermit{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.BudgetPermit{}, err
	}
	p.Permit.Fresh = true
	return p.Permit, nil
}

func (s *AutopilotStore) SettleBudget(ctx context.Context, in contract.BudgetSettlement) (_ contract.BudgetPermit, storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	if !autopilotID(in.ID) || !autopilotID(in.TaskID) || in.Epoch == "" || len(in.Epoch) > 128 || in.InputTokens < 0 || in.InputTokens > 1_000_000_000 || in.OutputTokens < 0 || in.OutputTokens > 1_000_000_000 || !in.Attempted && (in.InputTokens != 0 || in.OutputTokens != 0 || in.Estimated) {
		return contract.BudgetPermit{}, contract.ErrInvalid
	}
	tx, err := autopilotDataTx(ctx, s.db)
	if err != nil {
		return contract.BudgetPermit{}, err
	}
	defer func() { _ = tx.Rollback() }()
	v, err := autopilotLockTask(ctx, tx, in.TaskID)
	if err != nil {
		return contract.BudgetPermit{}, err
	}
	p, err := readBudgetPermit(ctx, tx, in.TaskID, in.ID)
	if err != nil {
		return contract.BudgetPermit{}, err
	}
	fingerprint := budgetSettlementFingerprint(in)
	if p.Settlement != "" {
		if p.Settlement != fingerprint {
			return contract.BudgetPermit{}, contract.ErrConflict
		}
		return p.Permit, nil
	}
	if v.Document.Task.Epoch != in.Epoch {
		return contract.BudgetPermit{}, contract.ErrOwnership
	}
	// Normal completion cannot prove delivery after recovery. A future explicit
	// reconciliation command must establish that proof before releasing usage.
	if p.Permit.Status == "unknown" || p.Permit.Epoch != in.Epoch {
		return contract.BudgetPermit{}, contract.ErrConflict
	}
	state, err := readBudgetState(ctx, tx, in.TaskID)
	if err != nil {
		return contract.BudgetPermit{}, err
	}
	if p.Permit.Kind == "target" {
		if in.InputTokens != 0 || in.OutputTokens != 0 || in.Estimated {
			return contract.BudgetPermit{}, contract.ErrInvalid
		}
		if !in.Attempted {
			state.TargetAttempts--
		}
	} else {
		state.InputTokens -= p.Permit.InputTokens
		state.OutputTokens -= p.Permit.OutputTokens
		if p.Permit.Estimated {
			state.EstimatedPermits--
		}
		if in.Attempted {
			state.InputTokens += in.InputTokens
			state.OutputTokens += in.OutputTokens
			if in.Estimated {
				state.EstimatedPermits++
			}
		} else {
			state.ModelCalls--
			if p.Permit.PreStart {
				state.PreStartCalls--
			}
		}
	}
	limits := v.Document.Task.Limits
	if state.TargetAttempts > limits.TargetAttempts || state.ModelCalls > limits.ModelCalls || state.InputTokens+state.OutputTokens > limits.Tokens || !v.Document.Task.StartedAt.IsZero() && !v.Document.Task.DeadlineAt.After(time.Now()) {
		state.Exhausted = true
	}
	p.Permit.Status = "settled"
	p.Permit.Attempted = in.Attempted
	p.Permit.InputTokens = in.InputTokens
	p.Permit.OutputTokens = in.OutputTokens
	p.Permit.Estimated = in.Estimated
	p.Settlement = fingerprint
	raw, err := json.Marshal(p)
	if err != nil {
		return contract.BudgetPermit{}, err
	}
	if _, err = tx.ExecContext(ctx, `UPDATE autopilot_budget_permits SET document=$3::jsonb WHERE id=$1 AND task_id=$2`, in.ID, in.TaskID, raw); err != nil {
		return contract.BudgetPermit{}, err
	}
	if err = writeBudgetState(ctx, tx, in.TaskID, state); err != nil {
		return contract.BudgetPermit{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.BudgetPermit{}, err
	}
	return p.Permit, nil
}
