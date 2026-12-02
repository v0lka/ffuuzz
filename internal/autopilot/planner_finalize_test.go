package autopilot

import (
	"context"
	"errors"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func TestFinalizeWaitsForRunningPlannerInteraction(t *testing.T) {
	f := foundation(t, true, 1)
	accepted, err := f.service.beginPlannerTurn(context.Background(), plannerTurnRequest{Command: f.cmd("planner"), ClaimID: uuid.NewString()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("premature"), State: contract.Failed}); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("task finalized while Planner could still dispatch", err)
	}
	f.store.mu.Lock()
	view := f.store.docs[f.id]
	turn := view.Document.PlannerTurns[accepted.EntityID]
	turn.Status = "interrupted"
	view.Document.PlannerTurns[turn.ID] = turn
	f.store.docs[f.id] = view
	f.store.mu.Unlock()
	if _, err := f.service.Finalize(context.Background(), FinalizeRequest{Command: f.cmd("reconciled"), State: contract.Failed}); err != nil {
		t.Fatal("interrupted Planner blocked terminal reconciliation", err)
	}
}
