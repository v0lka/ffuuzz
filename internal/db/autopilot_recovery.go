package db

import (
	"context"
	"encoding/json"
	"time"

	"ffuuzz/internal/autopilot/contract"
)

// Recover adopts only old, unfinished or unresolved task documents. Effects are
// never replayed: accepted/running actions and resources become unknown, while
// their request keys and exact external identities remain available for review.
func (s *AutopilotStore) Recover(ctx context.Context, epoch string) (storageErr error) {
	defer normalizeAutopilotError(&storageErr)
	if epoch == "" || len(epoch) > 128 {
		return contract.ErrInvalid
	}
	for {
		n, err := s.recoverBatch(ctx, epoch)
		if err != nil {
			return err
		}
		if n == 0 {
			return nil
		}
	}
}

func (s *AutopilotStore) recoverBatch(ctx context.Context, epoch string) (int, error) {
	tx, err := autopilotDataTx(ctx, s.db)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback() }()
	var candidates []struct {
		ID          string `db:"id"`
		Bytes       int64  `db:"bytes"`
		Outstanding bool   `db:"outstanding"`
		Attempts    bool   `db:"attempts"`
	}
	err = tx.SelectContext(ctx, &candidates, `SELECT id,octet_length(document::text) AS bytes,
	EXISTS(SELECT 1 FROM autopilot_budget_permits p WHERE p.task_id=autopilot_tasks.id AND p.document->'permit'->>'Status' IN ('reserved','unknown')) AS outstanding,
	EXISTS(SELECT 1 FROM autopilot_reproduction_attempts a WHERE a.task_id=autopilot_tasks.id AND a.state IN ('reserved','running','unknown') AND a.document->>'epoch'<>$1) AS attempts FROM autopilot_tasks
	 WHERE (COALESCE(document->'task'->>'epoch','')<>$1 AND (
	 COALESCE(document->'task'->>'state','') NOT IN ('completed','partial','failed','cancelled','interrupted')
 OR EXISTS(SELECT 1 FROM jsonb_each(document->'actions') a WHERE a.value->>'status' IN ('accepted','running','unknown'))
 OR EXISTS(SELECT 1 FROM jsonb_each(document->'resources') r WHERE r.value->>'status'<>'terminal')
	 OR EXISTS(SELECT 1 FROM autopilot_budget_permits p WHERE p.task_id=autopilot_tasks.id AND p.document->'permit'->>'Status' IN ('reserved','unknown'))
	 OR EXISTS(SELECT 1 FROM jsonb_each(document->'planner_turns') p WHERE p.value->>'status'='running')
	 OR EXISTS(SELECT 1 FROM jsonb_each(document->'fuzzer_steps') f WHERE f.value->>'observation_pending'='true')))
	 OR EXISTS(SELECT 1 FROM jsonb_each(document->'planner_turns') p
	 WHERE p.value->>'status'='running' AND COALESCE(p.value->>'epoch','')<>$1)
	 OR EXISTS(SELECT 1 FROM autopilot_reproduction_attempts a WHERE a.task_id=autopilot_tasks.id AND a.state IN ('reserved','running','unknown') AND a.document->>'epoch'<>$1)
 ORDER BY id LIMIT $2`, epoch, maintenanceBatchRows)
	if err != nil {
		return 0, err
	}
	processed, bytes := 0, int64(0)
	for _, candidate := range candidates {
		if processed > 0 && bytes+candidate.Bytes > maintenanceBatchBytes {
			break
		}
		id := candidate.ID
		v, err := autopilotLockTask(ctx, tx, id)
		if err != nil {
			return 0, err
		}
		d := v.Document
		if (d.Task.Epoch == epoch && !autopilotStalePlanner(d, epoch) && !candidate.Attempts) || (d.Task.State.Terminal() && !autopilotUnresolved(d) && !candidate.Outstanding && !candidate.Attempts) {
			continue
		}
		d.Task.Epoch = epoch
		d.Task.State = contract.Interrupted
		d.Task.Revision++
		d.Task.UpdatedAt = time.Now().UTC()
		for key, step := range d.Steps {
			if step.Status == "running" {
				step.Status = "interrupted"
				d.Steps[key] = step
			}
		}
		for key, action := range d.Actions {
			if action.Status == "accepted" || action.Status == "running" {
				action.Status = "unknown"
				d.Actions[key] = action
			}
		}
		for key, resource := range d.Resources {
			if resource.Status == "reserved" || resource.Status == "active" {
				resource.Status = "unknown"
				d.Resources[key] = resource
			}
		}
		for key, delegation := range d.Delegations {
			if delegation.Status == "running" {
				delegation.Status = "interrupted"
				if delegation.Execution != nil {
					delegation.Failure = &contract.RoleFailure{Code: "INTERRUPTED", Message: "Role execution was interrupted"}
					delegation.CleanupPending = autopilotStepUnresolved(d, delegation.StepID)
				}
				d.Delegations[key] = delegation
			}
		}
		for key, turn := range d.PlannerTurns {
			if turn.Status == "running" {
				turn.Status, turn.Reply = "interrupted", ""
				turn.Failure = &contract.RoleFailure{Code: "INTERRUPTED", Message: "Planner interaction was interrupted"}
				turn.FinishedAt = d.Task.UpdatedAt
				d.PlannerTurns[key] = turn
			}
		}
		if err = recoverAutopilotAttempts(ctx, tx, &d, epoch); err != nil {
			return 0, err
		}
		d.LastSeq++
		d.Events = append(d.Events, contract.Event{Seq: d.LastSeq, Revision: d.Task.Revision, Kind: "task_interrupted", EntityID: id, At: d.Task.UpdatedAt})
		if len(d.Events) > contract.MaxEvents {
			d.Events = d.Events[len(d.Events)-contract.MaxEvents:]
		}
		raw, err := json.Marshal(d)
		if err != nil {
			return 0, err
		}
		if err = autopilotWriteDocument(ctx, tx, id, raw, true); err != nil {
			return 0, err
		}
		// An old process may have dispatched a reserved permit. Keep its full
		// reservation and identity; recovery never proves that delivery was absent.
		if _, err = tx.ExecContext(ctx, `UPDATE autopilot_budget_permits SET document=jsonb_set(document,'{permit,Status}', '"unknown"'::jsonb)
 WHERE task_id=$1 AND document->'permit'->>'Status'='reserved'`, id); err != nil {
			return 0, err
		}
		processed++
		bytes += candidate.Bytes
	}
	if err = tx.Commit(); err != nil {
		return 0, err
	}
	return processed, nil
}

// A mismatched task epoch must not hide a still-running old Planner claim.
func autopilotStalePlanner(d contract.Document, epoch string) bool {
	for _, turn := range d.PlannerTurns {
		if turn.Status == "running" && turn.Epoch != epoch {
			return true
		}
	}
	return false
}

// Recovery reports only this role's retained work. Historical completed/partial
// role results and their provenance remain immutable when another role stops.
func autopilotStepUnresolved(d contract.Document, stepID string) bool {
	if d.FuzzerSteps[stepID].ObservationPending {
		return true
	}
	for _, action := range d.Actions {
		if action.StepID == stepID && action.Status != "completed" && action.Status != "failed" && action.Status != "cancelled" {
			return true
		}
	}
	for _, resource := range d.Resources {
		if d.Actions[resource.ActionID].StepID == stepID && resource.Status != "terminal" {
			return true
		}
	}
	return false
}
