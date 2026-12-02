package cli

import (
	"bytes"
	"context"
	"testing"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/config"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Startup uses real recovery and compaction even with public admission disabled.
func TestLiveAutopilotStartupCompactsSettledSnapshotsWhenDisabled(t *testing.T) {
	f := newAttemptServiceFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	seed := func(unresolved bool) contract.Snapshot {
		t.Helper()
		created, err := f.service.Create(ctx, autopilot.CreateRequest{Key: uuid.NewString(), Goal: "Retain startup fixture", BackendID: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		content := []byte("retained startup snapshot")
		snapshot := contract.Snapshot{ID: uuid.NewString(), TaskID: created.TaskID, Kind: "input", Content: content, SHA256: fuzzerSHA(content), Available: true, ExpiresAt: time.Now().Add(-time.Hour).Round(time.Microsecond).UTC()}
		// Storage fixtures can seed already-expired bytes without changing the clock.
		if err := f.store.PutSnapshot(ctx, snapshot, f.service.Epoch()); err != nil {
			t.Fatal(err)
		}
		view, err := f.store.Get(ctx, created.TaskID)
		if err != nil {
			t.Fatal(err)
		}
		doc := view.Document
		doc.Task.State = contract.Cancelled
		if unresolved {
			doc.Task.State = contract.Interrupted
			id := uuid.NewString()
			doc.Actions[id] = contract.Action{ID: id, Kind: "fixture", RequestKey: uuid.NewString(), Status: "unknown"}
		}
		doc.Task.Revision++
		doc.Task.UpdatedAt = time.Now().UTC()
		doc.LastSeq++
		receipt := contract.Receipt{TaskID: created.TaskID, KeyHash: uuid.NewString(), Fingerprint: "retention-fixture", Kind: "test_fixture", EntityID: created.TaskID, Revision: doc.Task.Revision, Seq: doc.LastSeq}
		doc.Receipts[receipt.KeyHash] = receipt
		doc.Events = append(doc.Events, contract.Event{Seq: doc.LastSeq, Revision: doc.Task.Revision, Kind: "test_fixture", EntityID: created.TaskID, At: doc.Task.UpdatedAt})
		if _, err := f.store.Save(ctx, contract.Write{Document: doc, ExpectedRevision: view.Document.Task.Revision, Receipt: receipt}); err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	settled, unresolved := seed(false), seed(true)
	cfg := config.DefaultConfig()
	cfg.AutopilotEnabled = false
	b := runtimeBuilder{cfg: cfg, logger: zerolog.Nop(), storage: runtimeStorage{database: f.database}}
	defer func() {
		cleanup, stop := context.WithTimeout(context.Background(), 10*time.Second)
		defer stop()
		if b.components.Autopilot != nil {
			if err := b.components.Autopilot.Close(cleanup); err != nil {
				t.Error(err)
			}
		}
	}()
	if err := b.prepareAutopilot(ctx); err != nil {
		t.Fatal(err)
	}
	// Physical rows distinguish reclamation from an already-expired read projection.
	for _, expected := range []contract.Snapshot{settled, unresolved} {
		var actual contract.Snapshot
		if err := f.database.DB.QueryRowContext(ctx, `SELECT id,task_id,kind,sha256,content,expires_at,available FROM autopilot_snapshots WHERE id=$1`, expected.ID).
			Scan(&actual.ID, &actual.TaskID, &actual.Kind, &actual.SHA256, &actual.Content, &actual.ExpiresAt, &actual.Available); err != nil {
			t.Fatal(err)
		}
		if actual.ID != expected.ID || actual.TaskID != expected.TaskID || actual.Kind != expected.Kind || actual.SHA256 != expected.SHA256 || !actual.ExpiresAt.Equal(expected.ExpiresAt) {
			t.Fatal("startup compaction changed snapshot identity")
		}
		if expected.ID == settled.ID {
			if actual.Available || len(actual.Content) != 0 {
				t.Fatal("disabled autopilot skipped startup compaction")
			}
		} else if !actual.Available || !bytes.Equal(actual.Content, expected.Content) {
			t.Fatal("startup compaction erased unresolved evidence")
		}
	}
	view, err := b.execution.autopilotTasks.Get(ctx, unresolved.TaskID)
	if err != nil || view.Document.Task.Epoch != b.execution.autopilotTasks.Epoch() || view.Document.Task.State != contract.Interrupted {
		t.Fatal("startup did not recover unresolved history before maintenance", err)
	}
}
