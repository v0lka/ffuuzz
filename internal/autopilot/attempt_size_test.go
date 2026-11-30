package autopilot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

func attemptSizeSnapshot(t *testing.T, f fixture, req ReserveAttemptRequest, size int64) ReserveAttemptRequest {
	t.Helper()
	snapshot, err := f.service.GetSnapshot(context.Background(), f.id, req.Source.SnapshotID)
	if err != nil {
		t.Fatal(err)
	}
	var bundle attemptBundle
	if err := json.Unmarshal(snapshot.Content, &bundle); err != nil {
		t.Fatal(err)
	}
	bundle.Evidence[0].ArtifactSizeBytes = size
	content, err := json.Marshal(bundle)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.NewString()
	if err := f.service.PutSnapshot(context.Background(), contract.Snapshot{ID: id, TaskID: f.id, Kind: "triage_evidence", Content: content, ExpiresAt: snapshot.ExpiresAt}); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	req.Source.SnapshotID, req.Source.SnapshotSHA256 = id, hex.EncodeToString(sum[:])
	return req
}

func TestAttemptNewReservationRequiresExactPinnedArtifactSize(t *testing.T) {
	for _, scenario := range []string{"unknown", "negative", "oversized", "mismatch", "legacy_snapshot", "maximum"} {
		t.Run(scenario, func(t *testing.T) {
			f, ledger, req := attemptFoundation(t)
			want := contract.ErrInvalid
			switch scenario {
			case "unknown":
				req.Source.ArtifactSizeBytes, want = 0, contract.ErrExecutionInputsUnavailable
			case "negative":
				req.Source.ArtifactSizeBytes = -1
			case "oversized":
				req.Source.ArtifactSizeBytes = contract.MaxAttemptArtifactBytes + 1
			case "mismatch":
				req.Source.ArtifactSizeBytes++
				want = contract.ErrPermission
			case "legacy_snapshot":
				req = attemptSizeSnapshot(t, f, req, 0)
				want = contract.ErrPermission
			case "maximum":
				req.Source.ArtifactSizeBytes = contract.MaxAttemptArtifactBytes
				req = attemptSizeSnapshot(t, f, req, req.Source.ArtifactSizeBytes)
			}
			req.Command = f.cmd("size/reserve")
			before, _ := f.service.Get(context.Background(), f.id)
			record, err := f.service.ReserveReproductionAttempt(context.Background(), req)
			if scenario == "maximum" {
				if err != nil || record == nil || record.Source.ArtifactSizeBytes != contract.MaxAttemptArtifactBytes {
					t.Fatal(record, err)
				}
				return
			}
			if !errors.Is(err, want) || record != nil {
				t.Fatal("invalid size was admitted", record, err)
			}
			after, _ := f.service.Get(context.Background(), f.id)
			if len(after.Document.Actions) != len(before.Document.Actions) || len(after.Document.Resources) != len(before.Document.Resources) || len(ledger.records) != 0 {
				t.Fatal("failed size validation left partial bookkeeping")
			}
		})
	}
}

func TestAttemptLegacySizeReceiptSurvivesStopAndExpiry(t *testing.T) {
	f, ledger, req := attemptFoundation(t)
	record, err := f.service.ReserveReproductionAttempt(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	// Reconstruct a coherent already-committed pre-size fixture, not an upgrade
	// operation. Production never rewrites this immutable source or its snapshot.
	func() {
		ledger.mu.Lock()
		defer ledger.mu.Unlock()
		f.store.mu.Lock()
		defer f.store.mu.Unlock()
		snapshot := f.store.snapshots[f.id+req.Source.SnapshotID]
		var bundle attemptBundle
		if err := json.Unmarshal(snapshot.Content, &bundle); err != nil {
			t.Fatal(err)
		}
		bundle.Evidence[0].ArtifactSizeBytes = 0
		snapshot.Content, err = json.Marshal(bundle)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(snapshot.Content)
		snapshot.SHA256 = hex.EncodeToString(sum[:])
		snapshot.ExpiresAt = time.Now().Add(-time.Hour)
		f.store.snapshots[f.id+snapshot.ID] = snapshot
		req.Source.ArtifactSizeBytes, req.Source.SnapshotSHA256 = 0, snapshot.SHA256
		legacy := ledger.records[record.ID]
		legacy.Source = req.Source
		ledger.records[record.ID] = legacy
		legacyIdentity := identity(f.id, req.Key, "reproduction_reserved", struct {
			Delegation string
			Source     contract.AttemptSource
			Runs       int
		}{req.DelegationID, req.Source, req.Runs})
		view := f.store.docs[f.id]
		receipt := view.Document.Receipts[legacyIdentity.KeyHash]
		receipt.Fingerprint = legacyIdentity.Fingerprint
		view.Document.Receipts[legacyIdentity.KeyHash] = receipt
		f.store.docs[f.id], f.store.keys[legacyIdentity.KeyHash] = view, receipt
	}()
	if _, err := f.service.Stop(context.Background(), f.cmd("size/stop")); err != nil {
		t.Fatal(err)
	}
	saved, err := f.service.GetReproductionAttempt(context.Background(), f.id, record.ID)
	if err != nil || saved.Source.ArtifactSizeBytes != 0 || saved.State != contract.AttemptCancelled {
		t.Fatal(saved, err)
	}
	retry, err := f.service.ReserveReproductionAttempt(context.Background(), req)
	if err != nil || retry.ID != record.ID || retry.Source != saved.Source {
		t.Fatal("legacy receipt was revalidated as new work", retry, err)
	}
	req.Source.ArtifactSizeBytes = 1234
	if _, err := f.service.ReserveReproductionAttempt(context.Background(), req); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("adding a size changed the meaning of an old receipt", err)
	}
}

func TestTriageEvidenceSizeKeepsLegacyReadButRejectsInvalidBounds(t *testing.T) {
	for _, size := range []int64{0, 1234, contract.MaxAttemptArtifactBytes, -1, contract.MaxAttemptArtifactBytes + 1} {
		_, binding, host, backend := triageFixture(t)
		finding := backend.info.FindingRefs[0]
		evidence := backend.evidence[finding]
		evidence.ArtifactSizeBytes = size
		backend.evidence[finding] = evidence
		got, err := host.evidence(context.Background(), binding, backend.info, finding)
		if size < 0 || size > contract.MaxAttemptArtifactBytes {
			if !errors.Is(err, contract.ErrPermission) {
				t.Fatal(size, err)
			}
		} else if err != nil || got.ArtifactSizeBytes != size {
			t.Fatal(size, got, err)
		}
	}
}
