package autopilot

import (
	"context"
	"errors"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
)

func TestTriageEvidenceSnapshotRetentionAndImmutableIdentity(t *testing.T) {
	f := foundation(t, false, 1)
	ctx := context.Background()
	snapshot := contract.Snapshot{ID: uuid.NewString(), TaskID: f.id, Kind: "triage_evidence", Content: []byte(`{"schema_version":1}`), ExpiresAt: time.Now().Add(time.Hour)}
	if err := f.service.PutSnapshot(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	if err := f.service.PutSnapshot(ctx, snapshot); err != nil {
		t.Fatal("identical retained evidence was not idempotent", err)
	}
	changed := snapshot
	changed.Content = []byte(`{"schema_version":2}`)
	if err := f.service.PutSnapshot(ctx, changed); !errors.Is(err, contract.ErrConflict) {
		t.Fatal("retained evidence changed under the same identity", err)
	}
	for _, expiry := range []time.Time{time.Now().Add(-time.Second), time.Now().Add(25 * time.Hour)} {
		invalid := snapshot
		invalid.ID, invalid.ExpiresAt = uuid.NewString(), expiry
		if err := f.service.PutSnapshot(ctx, invalid); !errors.Is(err, contract.ErrInvalid) {
			t.Fatal("evidence retention limit was not enforced", err)
		}
	}
	if _, err := f.service.GetSnapshot(ctx, uuid.NewString(), snapshot.ID); !errors.Is(err, contract.ErrNotFound) {
		t.Fatal("foreign task could read retained evidence", err)
	}
}

func TestTriageEvidenceSnapshotDoesNotGrantInputAuthority(t *testing.T) {
	f := foundation(t, false, 1)
	ctx := context.Background()
	snapshot := contract.Snapshot{ID: uuid.NewString(), TaskID: f.id, Kind: "triage_evidence", Content: []byte(`{"schema_version":1}`), ExpiresAt: time.Now().Add(time.Hour)}
	if err := f.service.PutSnapshot(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	view, err := f.service.Get(ctx, f.id)
	if err != nil {
		t.Fatal(err)
	}
	step := f.steps[0]
	step.Role = "triage"
	input := roles.Input{Input: roles.RoleInput{Sources: []roles.Source{{Kind: "snapshot", ID: snapshot.ID}}}}
	factory := &RoleFactory{service: f.service}
	if err := factory.checkSources(ctx, &view.Document, step, input); !errors.Is(err, contract.ErrPermission) {
		t.Fatal("retained evidence became an independently selectable input", err)
	}
}
