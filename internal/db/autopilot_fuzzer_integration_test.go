package db

import (
	"context"
	"reflect"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func TestAutopilotPendingFuzzerObservationIsUnresolved(t *testing.T) {
	stepID := uuid.NewString()
	d := contract.Document{Task: contract.Task{State: contract.Completed}, FuzzerSteps: map[string]contract.FuzzerStep{stepID: {StepID: stepID, ObservationPending: true}}}
	if !autopilotUnresolved(d) || !autopilotStepUnresolved(d, stepID) {
		t.Fatal("pending terminal marker disappeared behind terminal task state")
	}
	state := d.FuzzerSteps[stepID]
	state.ObservationPending = false
	d.FuzzerSteps[stepID] = state
	if autopilotUnresolved(d) || autopilotStepUnresolved(d, stepID) {
		t.Fatal("settled terminal observation remained unresolved")
	}
}

func TestLiveAutopilotPendingFuzzerObservationSurvivesRecoveryAndBlocksCompaction(t *testing.T) {
	db, store, first := autopilotFixture(t)
	ctx := context.Background()
	snapshot := autopilotTestSnapshot(first.Document.Task.ID, "private retained execution bytes", time.Now().Add(-time.Hour))
	snapshot.Kind = "execution_input"
	if err := store.PutSnapshot(ctx, snapshot, first.Document.Task.Epoch); err != nil {
		t.Fatal(err)
	}
	stepID := uuid.NewString()
	pending := contract.FuzzerStep{StepID: stepID, Draft: []byte(`{"frozen":true}`), DraftSHA256: "retained-draft-digest", OperationRefs: []string{uuid.NewString()}, CredentialRefs: []string{}, CreateOperationID: uuid.NewString(), CampaignID: uuid.NewString(), StartOperationID: uuid.NewString(), RunID: uuid.NewString(), ObservationPending: true, ObservedStarted: true, RunStatus: "FINISHED"}
	accepted := autopilotNextWrite(t, first.Document, "terminal_resource_prefix")
	accepted.Document.Task.State = contract.Completed
	accepted.Document.FuzzerSteps = map[string]contract.FuzzerStep{stepID: pending}
	if _, err := store.Save(ctx, accepted); err != nil {
		t.Fatal(err)
	}
	if n, err := store.Compact(ctx, time.Now(), 128); err != nil || n != 0 {
		t.Fatal("compaction removed pending execution bytes", n, err)
	}
	epoch := uuid.NewString()
	if err := store.Recover(ctx, epoch); err != nil {
		t.Fatal(err)
	}
	view, err := store.Get(ctx, first.Document.Task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if view.Document.Task.Epoch != epoch || view.Document.Task.State != contract.Interrupted || !reflect.DeepEqual(view.Document.FuzzerSteps[stepID], pending) || !reflect.DeepEqual(view.Document.Receipts, accepted.Document.Receipts) || len(view.Document.Actions) != 0 || len(view.Document.Resources) != 0 {
		t.Fatal("recovery erased observation obligation or replayed work")
	}
	revision := view.Document.Task.Revision
	if err := store.Recover(ctx, epoch); err != nil {
		t.Fatal(err)
	}
	again, err := store.Get(ctx, first.Document.Task.ID)
	if err != nil || again.Document.Task.Revision != revision || !reflect.DeepEqual(again.Document.FuzzerSteps, view.Document.FuzzerSteps) {
		t.Fatal("same-epoch recovery repeated pending observation", err)
	}
	if n, err := store.Compact(ctx, time.Now(), 128); err != nil || n != 0 {
		t.Fatal("interrupted adoption pretended terminal observation resolved", n, err)
	}
	var available bool
	var retainedBytes int
	if err := db.DB.QueryRow(`SELECT available,octet_length(content) FROM autopilot_snapshots WHERE id=$1`, snapshot.ID).Scan(&available, &retainedBytes); err != nil || !available || retainedBytes == 0 {
		t.Fatal("pending private source was erased", err)
	}
	settled := autopilotNextWrite(t, view.Document, "fuzzer_observation_updated")
	settled.Control = true
	state := settled.Document.FuzzerSteps[stepID]
	state.ObservationPending = false
	settled.Document.FuzzerSteps[stepID] = state
	if _, err := store.Save(ctx, settled); err != nil {
		t.Fatal(err)
	}
	if n, err := store.Compact(ctx, time.Now(), 128); err != nil || n != 1 {
		t.Fatal("explicit terminal observation did not permit compaction", n, err)
	}
	if err := db.DB.QueryRow(`SELECT available,octet_length(content) FROM autopilot_snapshots WHERE id=$1`, snapshot.ID).Scan(&available, &retainedBytes); err != nil || available || retainedBytes != 0 {
		t.Fatal("settled private source was not tombstoned", err)
	}
}
