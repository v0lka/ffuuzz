package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
)

// AutopilotStore retains one bounded, prepaid document per task. Runtime stores
// receive the database's reserved control connections solely for Stop.
type AutopilotStore struct{ db, control *sqlx.DB }

var _ contract.Store = (*AutopilotStore)(nil)

// NewAutopilotStore supports caller-owned maintenance and isolated test pools.
func NewAutopilotStore(database *sqlx.DB) *AutopilotStore {
	return &AutopilotStore{db: database, control: database}
}

func (d *Database) NewAutopilotStore() *AutopilotStore {
	return &AutopilotStore{db: d.DB, control: d.controlDB()}
}

func normalizeAutopilotError(err *error) {
	normalizeStorageError(err)
	if *err == nil {
		return
	}
	if errors.Is(*err, model.ErrStorageLimit) {
		*err = errors.Join(contract.ErrLimit, *err)
		return
	}
	var pg *pq.Error
	if !errors.As(*err, &pg) {
		return
	}
	switch {
	case pg.Code == "55000" && pg.Message == "FFUUZZ_TASK_HISTORY_FROZEN":
		*err = errors.Join(contract.ErrStopped, *err)
	case pg.Code == "55000" && pg.Message == "FFUUZZ_RUNTIME_OWNERSHIP_LOST":
		*err = errors.Join(contract.ErrOwnership, ErrRuntimeOwnershipLost, *err)
	case pg.Code == "23505":
		*err = errors.Join(contract.ErrConflict, *err)
	case pg.Code == "22P02" || pg.Code == "23514" || pg.Code == "22001":
		*err = errors.Join(contract.ErrInvalid, *err)
	}
}

func autopilotID(id string) bool {
	u, err := uuid.Parse(id)
	return err == nil && u.String() == id
}

func autopilotReceiptValid(r contract.Receipt) bool {
	return autopilotID(r.TaskID) && len(r.KeyHash) > 0 && len(r.KeyHash) <= 128 &&
		len(r.Fingerprint) > 0 && len(r.Fingerprint) <= 128 && len(r.Kind) > 0 && len(r.Kind) <= 64 &&
		len(r.EntityID) <= 128 && r.Revision > 0 && r.Seq > 0
}

func autopilotReceiptMatch(old, requested contract.Receipt) (contract.Receipt, error) {
	if old.Fingerprint != requested.Fingerprint || old.Kind != requested.Kind {
		return contract.Receipt{}, contract.ErrConflict
	}
	return old, nil
}

// Lookup precedes mutable-state validation: retries observe the first accepted
// receipt even after Stop, a new revision or a new runtime epoch.
func (s *AutopilotStore) lookupReceipt(ctx context.Context, w contract.Write) (*contract.Receipt, error) {
	var raw []byte
	var err error
	if w.Create {
		err = s.db.GetContext(ctx, &raw, `SELECT document->'receipts'->$1::text FROM autopilot_tasks WHERE create_key=$1`, w.Receipt.KeyHash)
	} else {
		err = s.db.GetContext(ctx, &raw, `SELECT document->'receipts'->$2::text FROM autopilot_tasks WHERE id=$1`, w.Receipt.TaskID, w.Receipt.KeyHash)
	}
	if errors.Is(err, sql.ErrNoRows) || (err == nil && len(raw) == 0) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var receipt contract.Receipt
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return nil, err
	}
	matched, err := autopilotReceiptMatch(receipt, w.Receipt)
	return &matched, err
}

func autopilotDocumentBytes(w contract.Write) ([]byte, error) {
	d := w.Document
	if !autopilotReceiptValid(w.Receipt) || d.Task.ID != w.Receipt.TaskID ||
		d.Task.Revision != w.ExpectedRevision+1 || w.Receipt.Revision != d.Task.Revision ||
		w.Receipt.Seq != d.LastSeq || d.Receipts[w.Receipt.KeyHash] != w.Receipt ||
		len(d.Task.Epoch) == 0 || len(d.Task.Epoch) > 128 {
		return nil, contract.ErrInvalid
	}
	if len(d.Receipts) > contract.MaxReceipts || len(d.Events) > contract.MaxEvents ||
		len(d.Plans) > contract.MaxPlans || len(d.Steps) > contract.MaxSteps ||
		len(d.Delegations) > contract.MaxSteps || len(d.Actions) > contract.MaxActions ||
		len(d.Resources) > contract.MaxResources || len(d.Messages) > contract.MaxMessages {
		return nil, contract.ErrLimit
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return nil, errors.Join(contract.ErrInvalid, err)
	}
	if len(raw) > contract.MaxDocumentBytes {
		return nil, contract.ErrLimit
	}
	return raw, nil
}

// Quota is always acquired before control/task rows. A writer waiting for
// evidence capacity therefore cannot transitively block the independent Stop.
func autopilotDataTx(ctx context.Context, database *sqlx.DB) (*sqlx.Tx, error) {
	tx, err := database.BeginTxx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return nil, err
	}
	if _, err = tx.ExecContext(ctx, `SELECT id FROM storage_budget WHERE id FOR UPDATE`); err != nil {
		_ = tx.Rollback()
		return nil, err
	}
	return tx, nil
}

func autopilotLockTask(ctx context.Context, tx *sqlx.Tx, id string) (*contract.View, error) {
	var stopped bool
	err := tx.GetContext(ctx, &stopped, `SELECT cancel_requested FROM autopilot_task_controls WHERE task_id=$1 FOR SHARE`, id)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, contract.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var raw []byte
	if err = tx.GetContext(ctx, &raw, `SELECT document FROM autopilot_tasks WHERE id=$1 FOR UPDATE`, id); err != nil {
		return nil, err
	}
	v := &contract.View{StopRequested: stopped}
	if err = json.Unmarshal(raw, &v.Document); err != nil {
		return nil, err
	}
	return v, nil
}

func autopilotCanonicalLimit(ctx context.Context, tx *sqlx.Tx, raw []byte, control bool) error {
	// PostgreSQL's canonical JSONB representation includes structural spaces.
	var size int
	if err := tx.GetContext(ctx, &size, `SELECT octet_length($1::jsonb::text)`, raw); err != nil {
		return err
	}
	maximum := contract.MaxDocumentBytes - (256 << 10)
	if control {
		maximum = contract.MaxDocumentBytes
	}
	if size > maximum {
		return contract.ErrLimit
	}
	return nil
}

func autopilotWriteDocument(ctx context.Context, tx *sqlx.Tx, id string, raw []byte, control bool) error {
	if err := autopilotCanonicalLimit(ctx, tx, raw, control); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `UPDATE autopilot_tasks SET document=$2::jsonb WHERE id=$1`, id, raw)
	return err
}

func (s *AutopilotStore) Save(ctx context.Context, w contract.Write) (_ contract.Receipt, storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	if !autopilotReceiptValid(w.Receipt) {
		return contract.Receipt{}, contract.ErrInvalid
	}
	if old, err := s.lookupReceipt(ctx, w); err != nil {
		return contract.Receipt{}, err
	} else if old != nil {
		return *old, nil
	}
	raw, err := autopilotDocumentBytes(w)
	if err != nil {
		return contract.Receipt{}, err
	}
	tx, err := autopilotDataTx(ctx, s.db)
	if err != nil {
		return contract.Receipt{}, err
	}
	defer func() { _ = tx.Rollback() }()
	if w.Create {
		return s.create(ctx, tx, w, raw)
	}
	previous, err := autopilotLockTask(ctx, tx, w.Document.Task.ID)
	if err != nil {
		return contract.Receipt{}, err
	}
	if receipt, ok := previous.Document.Receipts[w.Receipt.KeyHash]; ok {
		return autopilotReceiptMatch(receipt, w.Receipt)
	}
	if previous.Document.Task.Epoch != w.Document.Task.Epoch {
		return contract.Receipt{}, contract.ErrOwnership
	}
	if previous.Document.Task.Revision != w.ExpectedRevision {
		return contract.Receipt{}, contract.ErrConflict
	}
	if err := autopilotValidateReportSeal(ctx, tx, previous.Document, w); err != nil {
		return contract.Receipt{}, err
	}
	if !w.AllowStopped {
		budget, err := readBudgetState(ctx, tx, w.Document.Task.ID)
		if err != nil {
			return contract.Receipt{}, err
		}
		if budget.Exhausted {
			return contract.Receipt{}, contract.ErrBudget
		}
	}
	if w.Document.Task.State.Terminal() {
		outstanding, err := autopilotOutstandingBudget(ctx, tx, w.Document.Task.ID)
		if err != nil {
			return contract.Receipt{}, err
		}
		if outstanding {
			return contract.Receipt{}, contract.ErrConflict
		}
		outstanding, err = autopilotOutstandingAttempts(ctx, tx, w.Document.Task.ID)
		if err != nil {
			return contract.Receipt{}, err
		}
		if outstanding {
			return contract.Receipt{}, contract.ErrConflict
		}
	}
	if previous.StopRequested && (!w.AllowStopped || (w.Document.Task.State != contract.Stopping &&
		w.Document.Task.State != contract.Cancelled && w.Document.Task.State != contract.Interrupted)) {
		return contract.Receipt{}, contract.ErrStopped
	}
	// Persisted receipts are indefinitely retained within the admitted bounded
	// command count; a caller cannot replace or delete an accepted identity.
	for key, old := range previous.Document.Receipts {
		if w.Document.Receipts[key] != old {
			return contract.Receipt{}, contract.ErrConflict
		}
	}
	if err = autopilotWriteDocument(ctx, tx, w.Document.Task.ID, raw, w.Control); err != nil {
		return contract.Receipt{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.Receipt{}, err
	}
	return w.Receipt, nil
}

func (s *AutopilotStore) create(ctx context.Context, tx *sqlx.Tx, w contract.Write, raw []byte) (contract.Receipt, error) {
	if w.ExpectedRevision != 0 || w.Document.Task.Revision != 1 || w.Document.ReportSeal != nil {
		return contract.Receipt{}, contract.ErrInvalid
	}
	// The common quota lock serializes competing admissions, including different
	// freshly generated task IDs carrying the same original create key.
	var prior []byte
	err := tx.GetContext(ctx, &prior, `SELECT document->'receipts'->$1::text FROM autopilot_tasks WHERE create_key=$1`, w.Receipt.KeyHash)
	if err == nil {
		var r contract.Receipt
		if err = json.Unmarshal(prior, &r); err != nil {
			return contract.Receipt{}, err
		}
		return autopilotReceiptMatch(r, w.Receipt)
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return contract.Receipt{}, err
	}
	if err = autopilotCanonicalLimit(ctx, tx, raw, false); err != nil {
		return contract.Receipt{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO autopilot_tasks(id,create_key,document) VALUES($1,$2,$3::jsonb)`, w.Document.Task.ID, w.Receipt.KeyHash, raw); err != nil {
		return contract.Receipt{}, err
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO autopilot_task_controls(task_id) VALUES($1)`, w.Document.Task.ID); err != nil {
		return contract.Receipt{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.Receipt{}, err
	}
	return w.Receipt, nil
}

// A seal closes effect admission at the same task lock used by budget writers.
// Its retained bytes remain immutable through terminal bookkeeping and recovery.
func autopilotValidateReportSeal(ctx context.Context, tx *sqlx.Tx, previous contract.Document, w contract.Write) error {
	if previous.ReportSeal != nil {
		if !reflect.DeepEqual(previous.ReportSeal, w.Document.ReportSeal) {
			return contract.ErrConflict
		}
		return nil
	}
	seal := w.Document.ReportSeal
	if seal == nil {
		return nil
	}
	if !w.Control || !autopilotID(seal.SourceRef) || !autopilotID(seal.ReportRef) || seal.SourceRef == seal.ReportRef || len(seal.Body) == 0 || len(seal.Body) > contract.MaxTaskReportBytes {
		return contract.ErrInvalid
	}
	var report contract.TaskReport
	if err := json.Unmarshal(seal.Body, &report); err != nil || report.SchemaVersion != 1 || report.Kind != "task_report" || report.TaskID != w.Document.Task.ID || report.SourceRef != seal.SourceRef {
		return contract.ErrInvalid
	}
	outstanding, err := autopilotOutstandingBudget(ctx, tx, w.Document.Task.ID)
	if err != nil {
		return err
	}
	if outstanding {
		return contract.ErrConflict
	}
	outstanding, err = autopilotOutstandingAttempts(ctx, tx, w.Document.Task.ID)
	if err != nil {
		return err
	}
	if outstanding {
		return contract.ErrConflict
	}
	budget, err := readBudgetState(ctx, tx, w.Document.Task.ID)
	if err != nil {
		return err
	}
	if report.Accounting.TargetAttempts != budget.TargetAttempts || report.Accounting.ModelCalls != budget.ModelCalls || report.Accounting.InputTokens != budget.InputTokens || report.Accounting.OutputTokens != budget.OutputTokens {
		return contract.ErrConflict
	}
	return nil
}

func (s *AutopilotStore) Get(ctx context.Context, id string) (_ *contract.View, storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	if !autopilotID(id) {
		return nil, contract.ErrInvalid
	}
	var raw []byte
	var budgetRaw []byte
	v := &contract.View{}
	err := s.db.QueryRowContext(ctx, `SELECT t.document,c.cancel_requested,COALESCE(b.document,'{}'::jsonb) FROM autopilot_tasks t JOIN autopilot_task_controls c ON c.task_id=t.id LEFT JOIN autopilot_budget_state b ON b.task_id=t.id WHERE t.id=$1`, id).Scan(&raw, &v.StopRequested, &budgetRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, contract.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	if err = json.Unmarshal(raw, &v.Document); err != nil {
		return nil, err
	}
	var budget autopilotBudgetState
	if err = json.Unmarshal(budgetRaw, &budget); err != nil {
		return nil, err
	}
	mergeBudgetUsage(&v.Document.Task, budget)
	v.BudgetRevision = budget.Revision
	return v, nil
}

func (s *AutopilotStore) List(ctx context.Context, limit, offset int) (_ []contract.Task, storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	if limit < 1 || limit > 50 || offset < 0 || offset > 1000000 {
		return nil, contract.ErrInvalid
	}
	rows, err := s.db.QueryContext(ctx, `SELECT t.document->'task',c.cancel_requested,COALESCE(b.document,'{}'::jsonb) FROM autopilot_tasks t JOIN autopilot_task_controls c ON c.task_id=t.id LEFT JOIN autopilot_budget_state b ON b.task_id=t.id ORDER BY t.document->'task'->>'created_at' DESC,t.id DESC LIMIT $1 OFFSET $2`, limit, offset)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []contract.Task{}
	for rows.Next() {
		var raw []byte
		var budgetRaw []byte
		var stopped bool
		if err := rows.Scan(&raw, &stopped, &budgetRaw); err != nil {
			return nil, err
		}
		var task contract.Task
		if err := json.Unmarshal(raw, &task); err != nil {
			return nil, err
		}
		var budget autopilotBudgetState
		if err = json.Unmarshal(budgetRaw, &budget); err != nil {
			return nil, err
		}
		mergeBudgetUsage(&task, budget)
		if stopped && !task.State.Terminal() {
			task.State = contract.Stopping
		}
		out = append(out, task)
	}
	return out, rows.Err()
}

func (s *AutopilotStore) RequestStop(ctx context.Context, id string) (storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	if !autopilotID(id) {
		return contract.ErrInvalid
	}
	// No parent read, quota transaction or dynamic receipt precedes this latch.
	result, err := s.control.ExecContext(ctx, `UPDATE autopilot_task_controls SET cancel_requested=TRUE WHERE task_id=$1`, id)
	if err != nil {
		return err
	}
	n, err := result.RowsAffected()
	if err == nil && n != 1 {
		return contract.ErrNotFound
	}
	return err
}
