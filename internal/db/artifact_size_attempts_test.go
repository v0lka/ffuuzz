package db

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func TestAutopilotAttemptArtifactSizeSerialization(t *testing.T) {
	a := contract.ReproductionAttempt{
		ID: uuid.NewString(), Epoch: "size-serialization", Runs: 1, State: contract.AttemptReserved,
		Owner:  contract.AttemptOwner{TaskID: uuid.NewString(), PlanVersion: 1, StepID: uuid.NewString(), DelegationID: uuid.NewString(), ActionID: uuid.NewString(), RequestKey: uuid.NewString()},
		Source: contract.AttemptSource{SnapshotID: uuid.NewString(), SnapshotSHA256: strings.Repeat("a", 64), EvidenceID: uuid.NewString(), FindingID: uuid.NewString(), CampaignID: uuid.NewString(), OccurrenceRunID: uuid.NewString(), ArtifactID: uuid.NewString(), ArtifactRunID: uuid.NewString(), ArtifactSHA256: strings.Repeat("b", 64)},
		Result: contract.AttemptResult{Verdict: "unknown", Runs: 1}, CreatedAt: time.Now().UTC(),
	}
	legacy, err := autopilotAttemptBytes(a)
	if err != nil || bytes.Contains(legacy, []byte(`"artifact_size_bytes"`)) {
		t.Fatal("legacy serialization gained a source field", string(legacy), err)
	}
	var decoded contract.ReproductionAttempt
	if err := json.Unmarshal(legacy, &decoded); err != nil {
		t.Fatal(err)
	}
	roundTrip, err := autopilotAttemptBytes(decoded)
	if err != nil || !bytes.Equal(legacy, roundTrip) {
		t.Fatal("legacy source changed on round trip", err)
	}
	for _, size := range []int64{-1, 0, 1, contract.MaxAttemptArtifactBytes, contract.MaxAttemptArtifactBytes + 1} {
		a.Source.ArtifactSizeBytes = size
		_, err := autopilotAttemptBytes(a)
		valid := size >= 0 && size <= contract.MaxAttemptArtifactBytes
		if valid && err != nil || !valid && !errors.Is(err, contract.ErrInvalid) {
			t.Fatal("unexpected stored size validation", size, err)
		}
	}
}

func TestLiveAutopilotAttemptArtifactSizeAdmission(t *testing.T) {
	f := newAttemptDBFixture(t, false)
	for _, tc := range []struct {
		name string
		size int64
		want error
	}{
		{"missing", 0, contract.ErrExecutionInputsUnavailable},
		{"negative", -1, contract.ErrInvalid},
		{"too_large", contract.MaxAttemptArtifactBytes + 1, contract.ErrInvalid},
		{"different_from_snapshot", f.attempt.Source.ArtifactSizeBytes + 1, contract.ErrPermission},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := f.attempt
			a.Source.ArtifactSizeBytes = tc.size
			w := attemptDBWrite(t, f.initial.Document, a, true, "", "")
			if _, err := f.store.SaveAttempt(context.Background(), w); !errors.Is(err, tc.want) {
				t.Fatal("unexpected admission", tc.size, err)
			}
			view, err := f.store.Get(context.Background(), a.Owner.TaskID)
			if err != nil || view.Document.Task.Revision != f.initial.Document.Task.Revision || len(view.Document.Actions) != 0 || len(view.Document.Resources) != 0 {
				t.Fatal("rejected size partially changed task", view, err)
			}
			if _, err := f.store.GetAttempt(context.Background(), a.Owner.TaskID, a.ID); !errors.Is(err, contract.ErrNotFound) {
				t.Fatal("rejected size left a record", err)
			}
		})
	}
	_ = reserveAttemptDB(t, f)
	assertBatchQuota(t, f.db)
}

// Seed the exact JSON shape accepted before size pinning, rather than granting
// new application admission an exception for legacy records.
func legacyArtifactSizeAttemptFixture(t *testing.T, state contract.AttemptState) (attemptDBFixture, contract.AttemptWrite) {
	t.Helper()
	f := newAttemptDBFixture(t, false)
	ctx := context.Background()
	snapshot, err := f.store.GetSnapshot(ctx, f.attempt.Owner.TaskID, f.attempt.Source.SnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	var bundle map[string]json.RawMessage
	if err := json.Unmarshal(snapshot.Content, &bundle); err != nil {
		t.Fatal(err)
	}
	var evidence []map[string]json.RawMessage
	if err := json.Unmarshal(bundle["evidence"], &evidence); err != nil {
		t.Fatal(err)
	}
	for _, entry := range evidence {
		delete(entry, "artifact_size_bytes")
	}
	bundle["evidence"] = attemptJSON(t, evidence)
	raw := attemptJSON(t, bundle)
	sum := sha256.Sum256(raw)
	f.attempt.Source.ArtifactSizeBytes = 0
	f.attempt.Source.SnapshotID, f.attempt.Source.SnapshotSHA256 = uuid.NewString(), hex.EncodeToString(sum[:])
	snapshot.ID, snapshot.SHA256, snapshot.Content = f.attempt.Source.SnapshotID, f.attempt.Source.SnapshotSHA256, raw
	if err := f.store.PutSnapshot(ctx, *snapshot, f.attempt.Epoch); err != nil {
		t.Fatal(err)
	}
	f.attempt.State = state
	if state == contract.AttemptRunning {
		f.attempt.ClaimID, f.attempt.StartedAt = uuid.NewString(), time.Now().Round(time.Microsecond).UTC()
	}
	w := attemptDBWrite(t, f.initial.Document, f.attempt, true, "", "")
	tx, err := autopilotDataTx(ctx, f.db.DB)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `INSERT INTO autopilot_reproduction_attempts(id,task_id,document) VALUES($1,$2,$3::jsonb)`, f.attempt.ID, f.attempt.Owner.TaskID, attemptJSON(t, f.attempt)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, `UPDATE autopilot_tasks SET document=$2::jsonb WHERE id=$1`, f.attempt.Owner.TaskID, attemptJSON(t, w.Write.Document)); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	return f, w
}

func TestLiveAutopilotAttemptArtifactSizeLegacyReceipt(t *testing.T) {
	f, w := legacyArtifactSizeAttemptFixture(t, contract.AttemptReserved)
	ctx := context.Background()
	if _, err := f.db.DB.Exec(`DELETE FROM autopilot_snapshots WHERE task_id=$1 AND id=$2`, f.attempt.Owner.TaskID, f.attempt.Source.SnapshotID); err != nil {
		t.Fatal(err)
	}
	if err := f.store.RequestStop(ctx, f.attempt.Owner.TaskID); err != nil {
		t.Fatal(err)
	}
	receipt, err := f.store.SaveAttempt(ctx, w)
	if err != nil || receipt != w.Write.Receipt {
		t.Fatal("legacy retry ran new admission checks", receipt, err)
	}
	changed := w
	changed.Write.Receipt.Fingerprint = "new-size-semantics"
	changed.Attempt.Source.ArtifactSizeBytes = 1234
	if _, err := f.store.SaveAttempt(ctx, changed); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("changed retry accepted", err)
	}
	record, err := f.store.GetAttempt(ctx, f.attempt.Owner.TaskID, f.attempt.ID)
	if err != nil || !reflect.DeepEqual(*record, f.attempt) {
		t.Fatal("retry rewrote legacy source", record, err)
	}
	assertBatchQuota(t, f.db)
}

func TestLiveAutopilotAttemptArtifactSizeImmutable(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(map[bool]string{false: "known", true: "legacy"}[legacy], func(t *testing.T) {
			var f attemptDBFixture
			if legacy {
				f, _ = legacyArtifactSizeAttemptFixture(t, contract.AttemptReserved)
			} else {
				f = newAttemptDBFixture(t, false)
				_ = reserveAttemptDB(t, f)
			}
			mutations := []string{`jsonb_set(document,'{source,artifact_size_bytes}','4321'::jsonb)`}
			if !legacy {
				mutations = append(mutations, `document #- '{source,artifact_size_bytes}'`)
			}
			for _, mutation := range mutations {
				if _, err := f.db.DB.Exec(`UPDATE autopilot_reproduction_attempts SET document=`+mutation+` WHERE id=$1`, f.attempt.ID); err == nil {
					t.Fatal("direct SQL changed pinned size", mutation)
				}
			}
			record, err := f.store.GetAttempt(context.Background(), f.attempt.Owner.TaskID, f.attempt.ID)
			if err != nil || record.Source != f.attempt.Source {
				t.Fatal("immutable source changed", record, err)
			}
			assertBatchQuota(t, f.db)
		})
	}
}

func TestLiveAutopilotAttemptArtifactSizeLegacyBookkeeping(t *testing.T) {
	for _, mode := range []string{"reserved_cancel", "running_cancel", "running_complete", "reserved_recover", "running_recover"} {
		t.Run(mode, func(t *testing.T) {
			state := contract.AttemptReserved
			if strings.HasPrefix(mode, "running_") {
				state = contract.AttemptRunning
			}
			f, prior := legacyArtifactSizeAttemptFixture(t, state)
			ctx := context.Background()
			if strings.HasSuffix(mode, "_recover") {
				if err := f.store.Recover(ctx, "new-size-epoch"); err != nil {
					t.Fatal(err)
				}
			} else {
				updated := f.attempt
				if mode == "running_cancel" {
					updated.CancelRequested = true
				} else {
					updated.FinishedAt = time.Now().Round(time.Microsecond).UTC()
					if mode == "reserved_cancel" {
						updated.State, updated.CancelRequested = contract.AttemptCancelled, true
						updated.Result = contract.AttemptResult{Verdict: "unknown", CompletionReason: "cancelled", Runs: 1}
					} else {
						updated.State = contract.AttemptCompleted
						updated.Result = contract.AttemptResult{Verdict: "inconclusive", CompletionReason: "completed", Runs: 1, CompletedRuns: 1}
					}
				}
				w := attemptDBWrite(t, prior.Write.Document, updated, false, f.attempt.State, f.attempt.ClaimID)
				if _, err := f.store.SaveAttempt(ctx, w); err != nil {
					t.Fatal("legacy bookkeeping failed", err)
				}
			}
			record, err := f.store.GetAttempt(ctx, f.attempt.Owner.TaskID, f.attempt.ID)
			if err != nil || record.Source != f.attempt.Source {
				t.Fatal("bookkeeping rewrote legacy source", record, err)
			}
			if strings.HasSuffix(mode, "_recover") && record.State != contract.AttemptInterrupted || mode == "running_cancel" && !record.CancelRequested || mode == "reserved_cancel" && record.State != contract.AttemptCancelled || mode == "running_complete" && record.State != contract.AttemptCompleted {
				t.Fatal("legacy bookkeeping lost state", record)
			}
			var hasSize bool
			if err := f.db.DB.GetContext(ctx, &hasSize, `SELECT document->'source' ? 'artifact_size_bytes' FROM autopilot_reproduction_attempts WHERE id=$1`, f.attempt.ID); err != nil || hasSize {
				t.Fatal("legacy source gained a size key", hasSize, err)
			}
			assertBatchQuota(t, f.db)
		})
	}
}
