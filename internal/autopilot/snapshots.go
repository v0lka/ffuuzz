package autopilot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
)

// PutSnapshot preserves original bytes. Reusing an ID with changed bytes fails
// in storage, including after payload expiry; the digest remains provenance.
func (s *TaskService) PutSnapshot(ctx context.Context, snapshot contract.Snapshot) error {
	ctx, finish, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer finish()
	if err := s.check(ctx); err != nil {
		return err
	}
	if !validID(snapshot.ID) || !validID(snapshot.TaskID) || snapshot.Kind != "input" && snapshot.Kind != "constraints" && snapshot.Kind != "report" && snapshot.Kind != "task_report" && snapshot.Kind != "execution_input" && snapshot.Kind != "triage_evidence" || len(snapshot.Content) == 0 || len(snapshot.Content) > contract.MaxSnapshotBytes || !snapshot.ExpiresAt.After(time.Now()) || snapshot.ExpiresAt.After(time.Now().Add(365*24*time.Hour)) {
		return public(contract.ErrInvalid)
	}
	if snapshot.Kind == "execution_input" {
		input, err := contract.ParseExecutionInput(snapshot.Content)
		if err != nil || input.TaskID != snapshot.TaskID || snapshot.ExpiresAt.After(time.Now().Add(24*time.Hour)) {
			return public(contract.ErrInvalid)
		}
	}
	if snapshot.Kind == "task_report" {
		view, err := s.Get(ctx, snapshot.TaskID)
		if err != nil {
			return err
		}
		seal := view.Document.ReportSeal
		if seal == nil || seal.ReportRef != snapshot.ID || !bytes.Equal(seal.Body, snapshot.Content) || len(snapshot.Content) > contract.MaxTaskReportBytes {
			return public(contract.ErrPermission)
		}
	}
	if snapshot.Kind == "triage_evidence" && snapshot.ExpiresAt.After(time.Now().Add(24*time.Hour)) {
		return public(contract.ErrInvalid)
	}
	if snapshot.Kind == "constraints" {
		if _, err := policy.Parse(snapshot.Content); err != nil {
			return public(contract.ErrInvalid)
		}
	}
	digest := sha256.Sum256(snapshot.Content)
	actual := hex.EncodeToString(digest[:])
	if snapshot.SHA256 != "" && snapshot.SHA256 != actual {
		return public(contract.ErrInvalid)
	}
	snapshot.SHA256, snapshot.Available = actual, true
	return public(s.store.PutSnapshot(ctx, snapshot, s.epoch))
}

func (s *TaskService) GetSnapshot(ctx context.Context, taskID, snapshotID string) (*contract.Snapshot, error) {
	ctx, finish, err := s.beginObservation(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	if !validID(taskID) || !validID(snapshotID) {
		return nil, public(contract.ErrInvalid)
	}
	if err := s.checkObservation(ctx); err != nil {
		return nil, err
	}
	snapshot, err := s.store.GetSnapshot(ctx, taskID, snapshotID)
	if err != nil {
		return nil, public(err)
	}
	if snapshot.TaskID != taskID || snapshot.ID != snapshotID {
		return nil, public(contract.ErrConflict)
	}
	if snapshot.Available {
		digest := sha256.Sum256(snapshot.Content)
		if hex.EncodeToString(digest[:]) != snapshot.SHA256 {
			return nil, public(contract.ErrConflict)
		}
	}
	return snapshot, nil
}

// Reuse the verified bytes from GetSnapshot; add only the caller's requirements.
func (s *TaskService) requireSnapshot(ctx context.Context, taskID, snapshotID, kind string) (*contract.Snapshot, error) {
	snapshot, err := s.GetSnapshot(ctx, taskID, snapshotID)
	if err != nil {
		return nil, err
	}
	if snapshot.Kind != kind || !snapshot.Available || !snapshot.ExpiresAt.After(time.Now()) {
		return nil, contract.ErrInvalid
	}
	return snapshot, nil
}
