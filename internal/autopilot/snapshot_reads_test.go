package autopilot

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

type observedSnapshotStore struct {
	contract.Store
	reads     atomic.Int32
	transform func(*contract.Snapshot)
}

func (s *observedSnapshotStore) GetSnapshot(ctx context.Context, task, id string) (*contract.Snapshot, error) {
	s.reads.Add(1)
	snapshot, err := s.Store.GetSnapshot(ctx, task, id)
	if err == nil && s.transform != nil {
		s.transform(snapshot)
	}
	return snapshot, err
}

// Identical frozen/current references are read once, but never cached across calls.
func TestAuthorizationReadsEachDistinctPolicyOnce(t *testing.T) {
	f := foundation(t, true, 1)
	delegation, err := f.service.AcceptDelegation(context.Background(), AcceptDelegationRequest{Command: f.cmd("delegate"), PlanVersion: 1, StepID: f.steps[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	store := &observedSnapshotStore{Store: f.store}
	f.service.store = store
	authorize := func() {
		t.Helper()
		if err := f.service.AuthorizeTool(context.Background(), f.id, delegation.EntityID, "inspect_inputs"); err != nil {
			t.Fatal(err)
		}
	}
	authorize()
	if n := store.reads.Swap(0); n != 1 {
		t.Fatal("identical policy read repeatedly", n)
	}
	current := addPolicy(t, f, fixturePolicy)
	if _, err = f.service.ApproveConstraints(context.Background(), ApproveConstraintsRequest{Command: f.cmd("approve"), ConstraintsRef: current, Limits: contract.DefaultLimits()}); err != nil {
		t.Fatal(err)
	}
	store.reads.Store(0)
	authorize()
	if n := store.reads.Swap(0); n != 2 {
		t.Fatal("different policy references not read independently", n)
	}
	f.store.mu.Lock()
	snapshot := f.store.snapshots[f.id+current]
	snapshot.ExpiresAt = time.Now().Add(-time.Second)
	f.store.snapshots[f.id+current] = snapshot
	f.store.mu.Unlock()
	if err = f.service.AuthorizeTool(context.Background(), f.id, delegation.EntityID, "inspect_inputs"); !errors.Is(err, contract.ErrInvalid) {
		t.Fatal("expired policy reused", err)
	}
	if store.reads.Load() != 2 {
		t.Fatal("policy cached across authorization requests")
	}
}

// Eliminating duplicate reads must preserve identity, integrity and expiry checks.
func TestPolicySingleReadRetainsSnapshotGuards(t *testing.T) {
	tests := []struct {
		name   string
		change func(*contract.Snapshot)
		want   error
	}{
		{"valid", func(*contract.Snapshot) {}, nil},
		{"foreign_task", func(s *contract.Snapshot) { s.TaskID = uuid.NewString() }, contract.ErrConflict},
		{"wrong_id", func(s *contract.Snapshot) { s.ID = uuid.NewString() }, contract.ErrConflict},
		{"changed_bytes", func(s *contract.Snapshot) { s.Content = append(s.Content, ' ') }, contract.ErrConflict},
		{"wrong_kind", func(s *contract.Snapshot) { s.Kind = "input" }, contract.ErrInvalid},
		{"unavailable", func(s *contract.Snapshot) { s.Available = false }, contract.ErrInvalid},
		{"expired", func(s *contract.Snapshot) { s.ExpiresAt = time.Now().Add(-time.Second) }, contract.ErrInvalid},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			f := foundation(t, false, 1)
			store := &observedSnapshotStore{Store: f.store, transform: test.change}
			f.service.store = store
			_, err := f.service.loadPolicy(context.Background(), f.id, f.constraints)
			if !errors.Is(err, test.want) {
				t.Fatal("snapshot guard changed", err)
			}
			if n := store.reads.Load(); n != 1 {
				t.Fatal("policy materialized repeatedly", n)
			}
		})
	}
}
