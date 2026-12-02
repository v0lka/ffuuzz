package db

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/jmoiron/sqlx"
)

var _ contract.AttemptStore = (*AutopilotStore)(nil)

func readAutopilotAttempt(ctx context.Context, q sqlx.QueryerContext, task, id string) (*contract.ReproductionAttempt, error) {
	var raw []byte
	err := q.QueryRowxContext(ctx, `SELECT document FROM autopilot_reproduction_attempts WHERE id=$1 AND task_id=$2`, id, task).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, contract.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	var attempt contract.ReproductionAttempt
	if err = json.Unmarshal(raw, &attempt); err != nil {
		return nil, err
	}
	return &attempt, nil
}

func (s *AutopilotStore) GetAttempt(ctx context.Context, task, id string) (_ *contract.ReproductionAttempt, storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	if !autopilotID(task) || !autopilotID(id) {
		return nil, contract.ErrInvalid
	}
	return readAutopilotAttempt(ctx, s.db, task, id)
}

func (s *AutopilotStore) ListAttempts(ctx context.Context, task string, limit, offset int) (_ []contract.ReproductionAttempt, storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	if !autopilotID(task) || limit < 1 || limit > 50 || offset < 0 || offset > 1000000 {
		return nil, contract.ErrInvalid
	}
	var exists bool
	if err := s.db.GetContext(ctx, &exists, `SELECT EXISTS(SELECT 1 FROM autopilot_tasks WHERE id=$1)`, task); err != nil {
		return nil, err
	}
	if !exists {
		return nil, contract.ErrNotFound
	}
	rows, err := s.db.QueryContext(ctx, `SELECT document FROM autopilot_reproduction_attempts WHERE task_id=$1 ORDER BY (document->>'created_at')::timestamptz DESC,id DESC LIMIT $2 OFFSET $3`, task, limit, offset)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	out := []contract.ReproductionAttempt{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, err
		}
		var attempt contract.ReproductionAttempt
		if err := json.Unmarshal(raw, &attempt); err != nil {
			return nil, err
		}
		out = append(out, attempt)
	}
	return out, rows.Err()
}

func autopilotAttemptBytes(a contract.ReproductionAttempt) ([]byte, error) {
	o, source := a.Owner, a.Source
	for _, id := range []string{a.ID, o.TaskID, o.StepID, o.DelegationID, o.ActionID, source.SnapshotID, source.EvidenceID, source.FindingID, source.CampaignID, source.OccurrenceRunID, source.ArtifactID, source.ArtifactRunID} {
		if !autopilotID(id) {
			return nil, contract.ErrInvalid
		}
	}
	for _, digest := range []string{source.SnapshotSHA256, source.ArtifactSHA256} {
		sum, err := hex.DecodeString(digest)
		if err != nil || len(sum) != 32 || hex.EncodeToString(sum) != digest {
			return nil, contract.ErrInvalid
		}
	}
	// Missing size is retained for pre-upgrade history and its bookkeeping.
	// Admission below requires a known size for every new record.
	if source.ArtifactSizeBytes < 0 || source.ArtifactSizeBytes > contract.MaxAttemptArtifactBytes {
		return nil, contract.ErrInvalid
	}
	if o.PlanVersion < 1 || len(o.RequestKey) == 0 || len(o.RequestKey) > 128 || len(a.Epoch) == 0 || len(a.Epoch) > 128 || a.Runs < 1 || a.Runs > 20 || a.CreatedAt.IsZero() || a.ClaimID != "" && !autopilotID(a.ClaimID) {
		return nil, contract.ErrInvalid
	}
	switch a.State {
	case contract.AttemptReserved, contract.AttemptRunning, contract.AttemptUnknown, contract.AttemptCompleted, contract.AttemptFailed, contract.AttemptCancelled, contract.AttemptInterrupted:
	default:
		return nil, contract.ErrInvalid
	}
	if a.State.Terminal() != !a.FinishedAt.IsZero() || (a.State == contract.AttemptRunning || a.State == contract.AttemptUnknown) && (a.ClaimID == "" || a.StartedAt.IsZero()) {
		return nil, contract.ErrInvalid
	}
	if !contract.ValidAttemptResult(a.State, a.Runs, a.Result) {
		return nil, contract.ErrInvalid
	}
	result, err := json.Marshal(a.Result)
	if err != nil {
		return nil, err
	}
	if len(result) > contract.MaxAttemptResultBytes {
		return nil, contract.ErrLimit
	}
	raw, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	if len(raw) > contract.MaxAttemptRecordBytes {
		return nil, contract.ErrLimit
	}
	return raw, nil
}

func autopilotAttemptLinks(d contract.Document, a contract.ReproductionAttempt) bool {
	o := a.Owner
	action, exists := d.Actions[o.ActionID]
	if !exists || action.ID != o.ActionID || action.StepID != o.StepID || action.Kind != "reproduce" || action.RequestKey != o.RequestKey {
		return false
	}
	for _, resource := range d.Resources {
		if resource.Kind != "reproduction" || resource.ActionID != o.ActionID || resource.ResourceID != a.ID {
			continue
		}
		if resource.RunID != a.Source.OccurrenceRunID {
			return false
		}
		if a.State.Terminal() {
			status := "failed"
			switch a.State {
			case contract.AttemptCompleted:
				status = "completed"
			case contract.AttemptCancelled:
				status = "cancelled"
			}
			return resource.Status == "terminal" && action.Status == status
		}
		if a.State == contract.AttemptReserved {
			return resource.Status == "reserved" && action.Status == "accepted"
		}
		if a.State == contract.AttemptRunning {
			return resource.Status == "active" && action.Status == "running"
		}
		return resource.Status == "unknown" && action.Status == "unknown"
	}
	return false
}

func validateAutopilotAttemptWrite(ctx context.Context, tx *sqlx.Tx, previous *contract.View, w contract.Write) error {
	if previous.Document.Task.Epoch != w.Document.Task.Epoch {
		return contract.ErrOwnership
	}
	if previous.Document.Task.Revision != w.ExpectedRevision {
		return contract.ErrConflict
	}
	if previous.Document.ReportSeal != nil || w.Document.ReportSeal != nil {
		return contract.ErrConflict
	}
	if !w.AllowStopped {
		budget, err := readBudgetState(ctx, tx, w.Document.Task.ID)
		if err != nil {
			return err
		}
		if budget.Exhausted {
			return contract.ErrBudget
		}
	}
	if previous.StopRequested && (!w.AllowStopped || (w.Document.Task.State != contract.Stopping && w.Document.Task.State != contract.Cancelled && w.Document.Task.State != contract.Interrupted)) {
		return contract.ErrStopped
	}
	for key, old := range previous.Document.Receipts {
		if w.Document.Receipts[key] != old {
			return contract.ErrConflict
		}
	}
	return nil
}

// SaveAttempt atomically binds one task action/resource to immutable attempt
// history. The reserved state is bookkeeping only and never enters replay.
func (s *AutopilotStore) SaveAttempt(ctx context.Context, in contract.AttemptWrite) (_ contract.Receipt, storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	w, a := in.Write, in.Attempt
	if w.Create || !autopilotReceiptValid(w.Receipt) || w.Receipt.TaskID != a.Owner.TaskID {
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
	attemptRaw, err := autopilotAttemptBytes(a)
	if err != nil {
		return contract.Receipt{}, err
	}
	if !autopilotAttemptLinks(w.Document, a) {
		return contract.Receipt{}, contract.ErrInvalid
	}
	tx, err := autopilotDataTx(ctx, s.db)
	if err != nil {
		return contract.Receipt{}, err
	}
	defer func() { _ = tx.Rollback() }()
	previous, err := autopilotLockTask(ctx, tx, a.Owner.TaskID)
	if err != nil {
		return contract.Receipt{}, err
	}
	if receipt, ok := previous.Document.Receipts[w.Receipt.KeyHash]; ok {
		return autopilotReceiptMatch(receipt, w.Receipt)
	}
	if err := validateAutopilotAttemptWrite(ctx, tx, previous, w); err != nil {
		return contract.Receipt{}, err
	}
	if in.Create {
		if err = validateAutopilotAttemptAdmission(ctx, tx, previous, a); err != nil {
			return contract.Receipt{}, err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO autopilot_reproduction_attempts(id,task_id,document) VALUES($1,$2,$3::jsonb)`, a.ID, a.Owner.TaskID, attemptRaw)
	} else {
		old, readErr := readAutopilotAttempt(ctx, tx, a.Owner.TaskID, a.ID)
		if readErr != nil {
			return contract.Receipt{}, readErr
		}
		if old.State != in.ExpectedState || old.ClaimID != in.ExpectedClaimID || old.Epoch != a.Epoch || old.Owner != a.Owner || old.Source != a.Source || old.Runs != a.Runs || !old.CreatedAt.Equal(a.CreatedAt) || old.State.Terminal() && !reflect.DeepEqual(*old, a) {
			return contract.Receipt{}, contract.ErrConflict
		}
		newClaim := old.State == contract.AttemptReserved && old.ClaimID == "" && a.State == contract.AttemptRunning
		claimChanged := old.ClaimID != a.ClaimID
		if claimChanged && !newClaim || !old.StartedAt.IsZero() && !old.StartedAt.Equal(a.StartedAt) || old.CancelRequested && !a.CancelRequested {
			return contract.Receipt{}, contract.ErrConflict
		}
		if old.State == contract.AttemptReserved && a.State == contract.AttemptReserved && !reflect.DeepEqual(*old, a) {
			return contract.Receipt{}, contract.ErrConflict
		}
		if previous.Document.Task.Epoch != a.Epoch {
			return contract.Receipt{}, contract.ErrOwnership
		}
		if old.State == contract.AttemptReserved && a.State == contract.AttemptRunning {
			owner := previous.Document.Delegations[a.Owner.DelegationID]
			step := previous.Document.Steps[a.Owner.StepID]
			if previous.StopRequested || previous.Document.Task.State != contract.Running || !previous.Document.Task.DeadlineAt.After(time.Now()) || previous.Document.Task.PlanVersion != a.Owner.PlanVersion || old.CancelRequested {
				return contract.Receipt{}, contract.ErrStopped
			}
			if owner.ID != a.Owner.DelegationID || owner.StepID != a.Owner.StepID || owner.PlanVersion != a.Owner.PlanVersion || owner.Status != "running" || owner.Epoch != a.Epoch || owner.Execution == nil || owner.Execution.RoleID != "triage" || step.ID != a.Owner.StepID || step.Role != "triage" || step.Status != "running" {
				return contract.Receipt{}, contract.ErrPermission
			}
		}
		_, err = tx.ExecContext(ctx, `UPDATE autopilot_reproduction_attempts SET document=$3::jsonb WHERE id=$1 AND task_id=$2`, a.ID, a.Owner.TaskID, attemptRaw)
	}
	if err != nil {
		return contract.Receipt{}, err
	}
	if w.Document.Task.State.Terminal() {
		budgetOutstanding, err := autopilotOutstandingBudget(ctx, tx, a.Owner.TaskID)
		if err != nil {
			return contract.Receipt{}, err
		}
		if budgetOutstanding {
			return contract.Receipt{}, contract.ErrConflict
		}
		outstanding, err := autopilotOutstandingAttempts(ctx, tx, a.Owner.TaskID)
		if err != nil {
			return contract.Receipt{}, err
		}
		if outstanding {
			return contract.Receipt{}, contract.ErrConflict
		}
	}
	if err = autopilotWriteDocument(ctx, tx, a.Owner.TaskID, raw, w.Control); err != nil {
		return contract.Receipt{}, err
	}
	if err = tx.Commit(); err != nil {
		return contract.Receipt{}, err
	}
	return w.Receipt, nil
}

// Startup recovery closes old unresolved work without replaying effects. A new
// process cannot infer a lost evaluator result; immutable claims stay fenced.
func recoverAutopilotAttempts(ctx context.Context, tx *sqlx.Tx, d *contract.Document, epoch string) error {
	var rows [][]byte
	if err := tx.SelectContext(ctx, &rows, `SELECT document FROM autopilot_reproduction_attempts WHERE task_id=$1 AND state IN ('reserved','running','unknown') AND document->>'epoch'<>$2 ORDER BY id FOR UPDATE`, d.Task.ID, epoch); err != nil {
		return err
	}
	for _, raw := range rows {
		var attempt contract.ReproductionAttempt
		if err := json.Unmarshal(raw, &attempt); err != nil {
			return err
		}
		attempt.State, attempt.FinishedAt = contract.AttemptInterrupted, d.Task.UpdatedAt
		attempt.Result.Verdict, attempt.Result.CompletionReason = "unknown", "process_interrupted"
		attempt.Result.ErrorCode, attempt.Result.Runs = "PROCESS_INTERRUPTED", attempt.Runs
		updated, err := json.Marshal(attempt)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE autopilot_reproduction_attempts SET document=$2::jsonb WHERE id=$1`, attempt.ID, updated); err != nil {
			return err
		}
		if action, exists := d.Actions[attempt.Owner.ActionID]; exists {
			action.Status = "failed"
			d.Actions[action.ID] = action
		}
		for id, resource := range d.Resources {
			if resource.ActionID == attempt.Owner.ActionID && resource.Kind == "reproduction" && resource.ResourceID == attempt.ID {
				resource.Status = "terminal"
				d.Resources[id] = resource
			}
		}
	}
	// Recovery computed cleanup before settling the metadata records above.
	for id, delegation := range d.Delegations {
		if delegation.Execution != nil && delegation.Execution.RoleID == "triage" && delegation.CleanupPending {
			delegation.CleanupPending = autopilotStepUnresolved(*d, delegation.StepID)
			d.Delegations[id] = delegation
		}
	}
	return nil
}

func autopilotOutstandingAttempts(ctx context.Context, q sqlx.QueryerContext, task string) (bool, error) {
	var outstanding bool
	err := q.QueryRowxContext(ctx, `SELECT EXISTS(SELECT 1 FROM autopilot_reproduction_attempts WHERE task_id=$1 AND state IN ('reserved','running','unknown'))`, task).Scan(&outstanding)
	return outstanding, err
}

func validateAutopilotAttemptAdmission(ctx context.Context, tx *sqlx.Tx, v *contract.View, a contract.ReproductionAttempt) error {
	d, o := v.Document, a.Owner
	if a.Source.ArtifactSizeBytes == 0 {
		return contract.ErrExecutionInputsUnavailable
	}
	if a.Source.ArtifactSizeBytes < 0 || a.Source.ArtifactSizeBytes > contract.MaxAttemptArtifactBytes {
		return contract.ErrInvalid
	}
	step, exists := d.Steps[o.StepID]
	delegation, delegated := d.Delegations[o.DelegationID]
	if v.StopRequested {
		return contract.ErrStopped
	}
	if d.Task.State != contract.Running || d.Task.Epoch != a.Epoch || d.Task.PlanVersion != o.PlanVersion || d.Task.ApprovedConstraintsRef == "" || d.Task.StartedAt.IsZero() || !d.Task.DeadlineAt.After(time.Now()) || !exists || step.ID != o.StepID || step.Role != "triage" || step.Status != "running" || !delegated || delegation.ID != o.DelegationID || delegation.StepID != o.StepID || delegation.PlanVersion != o.PlanVersion || delegation.Epoch != a.Epoch || delegation.Status != "running" || delegation.Execution == nil || delegation.Execution.RoleID != "triage" || a.State != contract.AttemptReserved || a.ClaimID != "" || a.CancelRequested || !a.StartedAt.IsZero() || !a.FinishedAt.IsZero() {
		return contract.ErrPermission
	}
	if _, exists := d.Actions[o.ActionID]; exists {
		return contract.ErrConflict
	}
	if a.Result.CompletedRuns != 0 || a.Result.MatchedRuns != 0 || a.Result.HealthyControls != 0 || len(a.Result.Samples) != 0 {
		return contract.ErrInvalid
	}
	var count int
	if err := tx.GetContext(ctx, &count, `SELECT count(*) FROM autopilot_reproduction_attempts WHERE task_id=$1`, o.TaskID); err != nil {
		return err
	}
	if count >= contract.MaxTaskAttempts {
		return contract.ErrLimit
	}
	snapshot, err := readAutopilotSnapshot(ctx, tx, o.TaskID, a.Source.SnapshotID)
	if err != nil {
		return err
	}
	if snapshot.Kind != "triage_evidence" || !snapshot.Available || !snapshot.ExpiresAt.After(time.Now()) || snapshot.SHA256 != a.Source.SnapshotSHA256 {
		return contract.ErrExecutionInputsUnavailable
	}
	sum := sha256.Sum256(snapshot.Content)
	if hex.EncodeToString(sum[:]) != snapshot.SHA256 || !autopilotAttemptSnapshotSource(snapshot.Content, d, a) {
		return contract.ErrPermission
	}
	// Shared row admission prevents both directions of manual/task contention.
	// Findings may be partitioned, so this logical ownership has no direct FK.
	var campaign, status string
	err = tx.QueryRowContext(ctx, `SELECT campaign_id,COALESCE(reproduce_status,'') FROM findings WHERE id=$1 FOR UPDATE`, a.Source.FindingID).Scan(&campaign, &status)
	if errors.Is(err, sql.ErrNoRows) {
		return contract.ErrNotFound
	}
	if err != nil {
		return err
	}
	if campaign != a.Source.CampaignID {
		return contract.ErrPermission
	}
	if status == "ENQUEUED" || status == "RUNNING" {
		return contract.ErrConflict
	}
	var occupied, occurrence bool
	if err := tx.GetContext(ctx, &occupied, `SELECT EXISTS(SELECT 1 FROM autopilot_reproduction_attempts WHERE finding_id=$1 AND state IN ('reserved','running','unknown'))`, a.Source.FindingID); err != nil {
		return err
	}
	if occupied {
		return contract.ErrConflict
	}
	if err := tx.GetContext(ctx, &occurrence, `SELECT EXISTS(SELECT 1 FROM finding_occurrences o JOIN campaign_runs r ON r.id=o.run_id AND r.campaign_id=o.campaign_id WHERE o.finding_id=$1 AND o.campaign_id=$2 AND o.run_id=$3)`, a.Source.FindingID, a.Source.CampaignID, a.Source.OccurrenceRunID); err != nil {
		return err
	}
	if !occurrence {
		return contract.ErrPermission
	}
	return nil
}

// Decode only the safe snapshot identity fields, not HTTP evidence payloads.
func autopilotAttemptSnapshotSource(raw []byte, d contract.Document, a contract.ReproductionAttempt) bool {
	delegation := d.Delegations[a.Owner.DelegationID]
	if delegation.Execution == nil {
		return false
	}
	input, valid := attemptStoredTriageAuthority(delegation.Execution.Input)
	inputSHA := sha256.Sum256(delegation.Execution.Input)
	if !valid || input.TaskID != a.Owner.TaskID || input.StepID != a.Owner.StepID || input.PlanVersion != a.Owner.PlanVersion || hex.EncodeToString(inputSHA[:]) != delegation.Execution.InputSHA256 {
		return false
	}
	var bundle struct {
		SchemaVersion  int    `json:"schema_version"`
		TaskID         string `json:"task_id"`
		StepID         string `json:"step_id"`
		PlanVersion    int64  `json:"plan_version"`
		ConstraintsRef string `json:"constraints_ref"`
		Input          struct {
			FindingRefs []string `json:"finding_refs"`
			RunRefs     []string `json:"run_refs"`
		} `json:"input"`
		Sources []struct {
			SourceRef   string `json:"source_ref"`
			CampaignRef string `json:"campaign_ref"`
			RunRef      string `json:"run_ref"`
		} `json:"sources"`
		Evidence []struct {
			EvidenceRef       string   `json:"evidence_ref"`
			FindingRef        string   `json:"finding_ref"`
			RunRefs           []string `json:"run_refs"`
			ArtifactRef       string   `json:"artifact_ref"`
			ArtifactState     string   `json:"artifact_state"`
			ArtifactSHA256    string   `json:"artifact_sha256"`
			ArtifactSizeBytes int64    `json:"artifact_size_bytes"`
			ArtifactRunRef    string   `json:"artifact_run_ref"`
			State             string   `json:"state"`
		} `json:"evidence"`
	}
	if json.Unmarshal(raw, &bundle) != nil || bundle.SchemaVersion != 1 || bundle.TaskID != a.Owner.TaskID || bundle.StepID != a.Owner.StepID || bundle.PlanVersion != a.Owner.PlanVersion || bundle.ConstraintsRef != input.ConstraintsRef || !autopilotAttemptMember(bundle.Input.FindingRefs, a.Source.FindingID) || !autopilotAttemptMember(bundle.Input.RunRefs, a.Source.OccurrenceRunID) {
		return false
	}
	selected := false
	for _, source := range bundle.Sources {
		accepted := false
		for _, selectedSource := range input.Input.Sources {
			accepted = accepted || selectedSource.Kind == "step_result" && selectedSource.ID == source.SourceRef
		}
		delegation, exists := d.Delegations[source.SourceRef]
		fuzzer := d.FuzzerSteps[delegation.StepID]
		if accepted && exists && delegation.Status == "completed" && delegation.Execution != nil && delegation.Execution.RoleID == "fuzzer" && delegation.Result != nil && delegation.PlanVersion <= a.Owner.PlanVersion && d.Steps[delegation.StepID].Role == "fuzzer" && source.CampaignRef == a.Source.CampaignID && source.RunRef == a.Source.OccurrenceRunID && fuzzer.CampaignID == source.CampaignRef && fuzzer.RunID == source.RunRef {
			fuzzerData, valid := attemptStoredFuzzerAuthority(delegation.Result.Data)
			if valid {
				selected = autopilotAttemptMember(fuzzerData.CampaignRefs, a.Source.CampaignID) && autopilotAttemptMember(fuzzerData.RunRefs, a.Source.OccurrenceRunID)
			}
		}
	}
	if !selected {
		return false
	}
	for _, evidence := range bundle.Evidence {
		if evidence.EvidenceRef != a.Source.EvidenceID || evidence.FindingRef != a.Source.FindingID || evidence.ArtifactRef != a.Source.ArtifactID || evidence.ArtifactSHA256 != a.Source.ArtifactSHA256 || evidence.ArtifactSizeBytes != a.Source.ArtifactSizeBytes || evidence.ArtifactRunRef != a.Source.ArtifactRunID || evidence.ArtifactState != "READY" || evidence.State != "ready" {
			continue
		}
		for _, run := range evidence.RunRefs {
			if run == a.Source.OccurrenceRunID {
				return true
			}
		}
	}
	return false
}

func autopilotAttemptMember(refs []string, wanted string) bool {
	for _, ref := range refs {
		if ref == wanted {
			return true
		}
	}
	return false
}
