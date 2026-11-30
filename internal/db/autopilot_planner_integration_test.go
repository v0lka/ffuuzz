package db

import (
	"context"
	"reflect"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func TestLiveAutopilotPlannerRecoveryRetainsDecisionsAndUnacknowledgedMessages(t *testing.T) {
	for _, kind := range []string{"planning", "terminal task", "adopted task epoch", "missing task epoch", "missing task state"} {
		t.Run(kind, func(t *testing.T) {
			db, store, first := autopilotFixture(t)
			ctx := context.Background()
			epoch := uuid.NewString()
			accepted := autopilotNextWrite(t, first.Document, "planner_started")
			if kind == "terminal task" || kind == "adopted task epoch" {
				accepted.Document.Task.State = contract.Completed
			}
			messageID, appliedID, turnID, historyID := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
			accepted.Document.Messages = []contract.Message{{ID: messageID, Kind: "user", Text: "Still pending."}, {ID: appliedID, Kind: "answer", Text: "Previously delivered.", Applied: true}}
			running := contract.PlannerTurn{ID: turnID, KeyHash: uuid.NewString(), ClaimID: uuid.NewString(), Epoch: first.Document.Task.Epoch,
				Status: "running", StartedAt: time.Now().UTC(), Decisions: []contract.PlannerDecision{
					{ID: uuid.NewString(), Index: 1, MessageIDs: []string{appliedID}, GoalVersion: 1, PlanVersion: 1, Acknowledged: true},
					{ID: uuid.NewString(), Index: 2, MessageIDs: []string{messageID}, GoalVersion: 1, PlanVersion: 1},
				}}
			history := contract.PlannerTurn{ID: historyID, KeyHash: uuid.NewString(), ClaimID: uuid.NewString(), Epoch: first.Document.Task.Epoch,
				Status: "completed", Reply: "A prior interaction ended.", PreparedPlanVersion: 1, StartedAt: time.Now().Add(-time.Minute).UTC(), FinishedAt: time.Now().UTC(), Decisions: []contract.PlannerDecision{}}
			accepted.Document.PlannerTurns = map[string]contract.PlannerTurn{turnID: running, historyID: history}
			if _, err := store.Save(ctx, accepted); err != nil {
				t.Fatal(err)
			}
			switch kind {
			case "adopted task epoch":
				if _, err := db.DB.Exec(`UPDATE autopilot_tasks SET document=jsonb_set(document,'{task,epoch}',to_jsonb($2::text)) WHERE id=$1`, first.Document.Task.ID, epoch); err != nil {
					t.Fatal(err)
				}
			case "missing task epoch":
				if _, err := db.DB.Exec(`UPDATE autopilot_tasks SET document=document#-'{task,epoch}' WHERE id=$1`, first.Document.Task.ID); err != nil {
					t.Fatal(err)
				}
			case "missing task state":
				if _, err := db.DB.Exec(`UPDATE autopilot_tasks SET document=document#-'{task,state}' WHERE id=$1`, first.Document.Task.ID); err != nil {
					t.Fatal(err)
				}
			}
			if err := store.Recover(ctx, epoch); err != nil {
				t.Fatal(err)
			}
			view, err := store.Get(ctx, first.Document.Task.ID)
			if err != nil {
				t.Fatal(err)
			}
			doc := view.Document
			recovered := doc.PlannerTurns[turnID]
			if doc.Task.Epoch != epoch || doc.Task.State != contract.Interrupted || recovered.Status != "interrupted" || recovered.Reply != "" || recovered.FinishedAt.IsZero() ||
				recovered.Failure == nil || recovered.Failure.Code != "INTERRUPTED" || recovered.Failure.Message != "Planner interaction was interrupted" || recovered.Failure.Retryable {
				t.Fatalf("recovery lost safe interrupted state: task=%#v turn=%#v", doc.Task, recovered)
			}
			if recovered.ID != running.ID || recovered.ClaimID != running.ClaimID || recovered.KeyHash != running.KeyHash || recovered.Epoch != running.Epoch || !recovered.StartedAt.Equal(running.StartedAt) ||
				!reflect.DeepEqual(recovered.Decisions, running.Decisions) || !reflect.DeepEqual(doc.PlannerTurns[historyID], history) || !reflect.DeepEqual(doc.Messages, accepted.Document.Messages) || !reflect.DeepEqual(doc.Receipts, accepted.Document.Receipts) {
				t.Fatal("recovery replayed/acknowledged work or changed immutable planner provenance")
			}
			if err := store.Recover(ctx, epoch); err != nil {
				t.Fatal(err)
			}
			again, err := store.Get(ctx, first.Document.Task.ID)
			if err != nil || again.Document.Task.Revision != doc.Task.Revision || !reflect.DeepEqual(again.Document.PlannerTurns, doc.PlannerTurns) {
				t.Fatal("same epoch recovery repeated interrupted turns", err)
			}
		})
	}
}

func TestLiveAutopilotPlannerRecoveryPreservesCurrentEpochLiveTurn(t *testing.T) {
	_, store, first := autopilotFixture(t)
	accepted := autopilotNextWrite(t, first.Document, "planner_started")
	id := uuid.NewString()
	accepted.Document.PlannerTurns = map[string]contract.PlannerTurn{id: {ID: id, ClaimID: uuid.NewString(), Epoch: first.Document.Task.Epoch, Status: "running"}}
	if _, err := store.Save(context.Background(), accepted); err != nil {
		t.Fatal(err)
	}
	if err := store.Recover(context.Background(), first.Document.Task.Epoch); err != nil {
		t.Fatal(err)
	}
	view, err := store.Get(context.Background(), first.Document.Task.ID)
	if err != nil || view.Document.Task.Revision != accepted.Document.Task.Revision || view.Document.PlannerTurns[id].Status != "running" {
		t.Fatal("recovery interrupted a current live claim", err)
	}
}

func TestLiveAutopilotCompactionWaitsForPlannerRecovery(t *testing.T) {
	db, store, first := autopilotFixture(t)
	ctx := context.Background()
	snapshot := autopilotTestSnapshot(first.Document.Task.ID, "accepted task input", time.Now().Add(-time.Hour))
	if err := store.PutSnapshot(ctx, snapshot, first.Document.Task.Epoch); err != nil {
		t.Fatal(err)
	}
	accepted := autopilotNextWrite(t, first.Document, "damaged_terminal")
	accepted.Document.Task.State = contract.Failed
	id := uuid.NewString()
	accepted.Document.PlannerTurns = map[string]contract.PlannerTurn{id: {ID: id, ClaimID: uuid.NewString(), Epoch: first.Document.Task.Epoch, Status: "running"}}
	if _, err := store.Save(ctx, accepted); err != nil {
		t.Fatal(err)
	}
	if n, err := store.Compact(ctx, time.Now(), 128); err != nil || n != 0 {
		t.Fatal("compaction discarded input of a running Planner claim", n, err)
	}
	var available bool
	if err := db.DB.QueryRow(`SELECT available FROM autopilot_snapshots WHERE id=$1`, snapshot.ID).Scan(&available); err != nil || !available {
		t.Fatal("compaction erased retained input", err)
	}
	if err := store.Recover(ctx, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	if n, err := store.Compact(ctx, time.Now(), 128); err != nil || n != 1 {
		t.Fatal("reconciled Planner retained expired input forever", n, err)
	}
}
