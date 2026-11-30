package autopilot

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func TestPlannerPreparationRejectsRolesOutsideSavedAnalysisIntent(t *testing.T) {
	for _, role := range []string{"fuzzer", "triage", "reporter"} {
		t.Run(role, func(t *testing.T) {
			f := planningIntentFixture(t)
			ctx := context.Background()
			claim := uuid.NewString()
			turn, err := f.service.beginPlannerTurn(ctx, plannerTurnRequest{Command: f.cmd("intent-turn"), ClaimID: claim})
			if err != nil {
				t.Fatal(err)
			}
			decision, err := f.service.openPlannerDecision(ctx, plannerDecisionRequest{Command: f.cmd("intent-decision"), TurnID: turn.EntityID, ClaimID: claim, Index: 1})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.service.acknowledgePlannerMessages(ctx, plannerAckRequest{Command: f.cmd("intent-ack"), TurnID: turn.EntityID, ClaimID: claim, DecisionID: decision.EntityID}); err != nil {
				t.Fatal(err)
			}
			plan := strictPlannerPlan(f)
			plan.Steps[0].Role = role
			preparation := plannerPreparation{service: f.service, taskID: f.id, turnID: turn.EntityID, claim: claim, goalVersion: 1}
			before, err := f.service.Get(ctx, f.id)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := preparation.propose(ctx, factoryJSON(t, plan), plan); !errors.Is(err, contract.ErrPermission) {
				t.Fatal("preparation bypassed trusted planning intent", err)
			}
			after, err := f.service.Get(ctx, f.id)
			if err != nil || !reflect.DeepEqual(before, after) || preparation.proof != nil {
				t.Fatal("rejected preparation changed receipts, version, usage or task state", after, err)
			}
		})
	}
}
