package autopilot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"

	"ffuuzz/internal/autopilot/contract"
)

// This proof is private to one accepted interaction. Neither model JSON nor a
// previously Ready task can manufacture a successful preparation outcome.
type plannerPreparedPlan struct {
	work                             context.Context
	turnID, claim, epoch, decisionID string
	goalVersion, planVersion         int64
	selectionHash, planHash          string
	receipt                          contract.Receipt
}

type plannerPreparation struct {
	service *TaskService
	// work is the owning interaction's context. It outlives the propose_plan
	// tool call: sp4rk v0.18 cancels each tool's derived context as soon as
	// the call completes, so a proof must never capture the tool context.
	work                  context.Context
	taskID, turnID, claim string
	goalVersion           int64
	proof                 *plannerPreparedPlan
	err                   error
}

func (p *plannerPreparation) propose(ctx context.Context, raw json.RawMessage, plan contract.Plan) (contract.Receipt, error) {
	view, err := p.service.Get(ctx, p.taskID)
	if err != nil {
		p.err = err
		return contract.Receipt{}, err
	}
	turn := view.Document.PlannerTurns[p.turnID]
	if len(turn.Decisions) == 0 {
		return contract.Receipt{}, contract.ErrConflict
	}
	decision := turn.Decisions[len(turn.Decisions)-1]
	selection := plannerSelectionHash(view.Document.Task)
	admit := func(doc *contract.Document) error {
		t := doc.PlannerTurns[p.turnID]
		last := contract.PlannerDecision{}
		if len(t.Decisions) > 0 {
			last = t.Decisions[len(t.Decisions)-1]
		}
		if !doc.Task.StartedAt.IsZero() || doc.Task.GoalVersion != p.goalVersion ||
			t.Status != "running" || t.ClaimID != p.claim || t.Epoch != p.service.epoch ||
			last.ID != decision.ID || last.Index != decision.Index || !last.Acknowledged || last.GoalVersion != p.goalVersion || last.PlanVersion != doc.Task.PlanVersion ||
			last.SelectionHash != selection || plannerSelectionHash(doc.Task) != selection || workspaceUnappliedMessages(doc) {
			return contract.ErrConflict
		}
		return admitPlanningIntent(doc, plan, "")
	}
	if err := admit(&view.Document); err != nil {
		p.err = err
		return contract.Receipt{}, err
	}
	plan.InputVersion = 1
	// Reject invalid content before dispatching any plan write. The model may
	// correct this observation within the existing decision budget; it cannot
	// turn a rejection into a prepared proof. Acceptance repeats these checks
	// under CAS. Authority changes and uncertain writes still end the turn.
	if plan.Version != view.Document.Task.PlanVersion+1 {
		return contract.Receipt{}, contract.ErrConflict
	}
	if err := validatePlan(plan, &view.Document); err != nil {
		if !errors.Is(err, contract.ErrInvalid) && !errors.Is(err, contract.ErrConflict) {
			p.err = err
		}
		return contract.Receipt{}, err
	}
	if err := p.service.validatePlannerInputs(ctx, &view.Document, plan); err != nil {
		if !errors.Is(err, contract.ErrInvalid) && !errors.Is(err, contract.ErrPermission) && !errors.Is(err, contract.ErrNotFound) {
			p.err = err
		}
		return contract.Receipt{}, err
	}
	key := commandIdentity(p.turnID, "plan", raw)
	expected := identity(p.taskID, key, "plan_accepted", plan)
	r, writeErr := p.service.plannerCommand(ctx, p.taskID, key, func(cmd Command) (contract.Receipt, error) {
		return p.service.putPlan(ctx, PutPlanRequest{Command: cmd, Plan: plan}, admit)
	})
	// An unknown write acknowledgement is reconciled only by reading this exact
	// command receipt. No model decision or plan write is repeated here.
	confirmed, readErr := p.service.Get(ctx, p.taskID)
	if readErr != nil {
		p.err = errors.Join(writeErr, readErr)
		return contract.Receipt{}, p.err
	}
	saved, exists := confirmed.Document.Receipts[expected.KeyHash]
	if !exists || saved.Fingerprint != expected.Fingerprint || saved.Kind != "plan_accepted" || saved.TaskID != p.taskID || saved.EntityID != p.taskID || saved.Revision < 1 || saved.Seq < 1 || writeErr == nil && saved != r {
		if writeErr == nil {
			writeErr = contract.ErrConflict
		}
		p.err = writeErr
		return contract.Receipt{}, writeErr
	}
	accepted := plan
	accepted.Steps = append([]contract.Step(nil), plan.Steps...)
	for i := range accepted.Steps {
		accepted.Steps[i].Status = "pending"
	}
	expectedTask := view.Document.Task
	expectedTask.State = contract.Ready
	proof := &plannerPreparedPlan{work: p.work, turnID: p.turnID, claim: p.claim, epoch: p.service.epoch,
		decisionID: decision.ID, goalVersion: p.goalVersion, planVersion: plan.Version,
		selectionHash: plannerSelectionHash(expectedTask), planHash: preparedPlanHash(accepted), receipt: saved}
	if confirmed.StopRequested {
		p.err = contract.ErrStopped
	} else {
		p.err = p.service.validatePreparedPlan(ctx, &confirmed.Document, proof)
	}
	if p.err != nil {
		return contract.Receipt{}, p.err
	}
	p.proof = proof
	return saved, nil
}

func preparedPlanHash(plan contract.Plan) string {
	raw, _ := json.Marshal(plan)
	raw, _ = canonicalJSON(raw)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func (p *plannerPreparation) ready(ctx context.Context) (bool, error) {
	if p.err != nil || p.proof == nil {
		return false, p.err
	}
	view, err := p.service.Get(ctx, p.taskID)
	if err != nil {
		return false, err
	}
	if view.StopRequested {
		return false, contract.ErrStopped
	}
	if err := p.service.validatePreparedPlan(ctx, &view.Document, p.proof); err != nil {
		return false, err
	}
	return true, nil
}

func (s *TaskService) validatePreparedPlan(ctx context.Context, doc *contract.Document, proof *plannerPreparedPlan) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if proof != nil && proof.work != nil && proof.work.Err() != nil {
		return proof.work.Err()
	}
	if proof == nil || doc.Task.ID != proof.receipt.TaskID || doc.Task.Epoch != s.epoch || proof.epoch != s.epoch || doc.Task.State != contract.Ready || !doc.Task.StartedAt.IsZero() ||
		doc.Task.GoalVersion != proof.goalVersion || doc.Task.PlanVersion != proof.planVersion || plannerSelectionHash(doc.Task) != proof.selectionHash ||
		workspaceUnappliedMessages(doc) || unansweredQuestions(doc) > 0 {
		return contract.ErrConflict
	}
	turn := doc.PlannerTurns[proof.turnID]
	if turn.Status != "running" || turn.ClaimID != proof.claim || turn.Epoch != proof.epoch || len(turn.Decisions) == 0 {
		return contract.ErrConflict
	}
	last := turn.Decisions[len(turn.Decisions)-1]
	if last.ID != proof.decisionID || !last.Acknowledged || last.GoalVersion != proof.goalVersion || last.PlanVersion+1 != proof.planVersion ||
		doc.Receipts[proof.receipt.KeyHash] != proof.receipt {
		return contract.ErrConflict
	}
	for _, plan := range doc.Plans {
		if plan.Version == proof.planVersion && plan.InputVersion == 1 && preparedPlanHash(plan) == proof.planHash {
			return nil
		}
	}
	return contract.ErrConflict
}
