package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

// Unsupported writes deliberately panic through the nil embedded interfaces:
// this fixture exercises real application reads without a command/worker path.
type attemptArtifactObservationStore struct {
	contract.Store
	contract.AttemptStore
	view   contract.View
	record contract.ReproductionAttempt
}

func (s *attemptArtifactObservationStore) Get(_ context.Context, taskID string) (*contract.View, error) {
	if taskID != s.view.Document.Task.ID {
		return nil, contract.ErrNotFound
	}
	doc, err := cloneRolePipelineDocument(s.view.Document)
	return &contract.View{Document: doc, StopRequested: s.view.StopRequested}, err
}

func (s *attemptArtifactObservationStore) GetAttempt(_ context.Context, taskID, attemptID string) (*contract.ReproductionAttempt, error) {
	if taskID != s.record.Owner.TaskID || attemptID != s.record.ID {
		return nil, contract.ErrNotFound
	}
	copy := s.record
	return &copy, nil
}

type attemptArtifactFindingReader struct {
	operations.FindingStore
	row   model.Finding
	reads int
}

func (r *attemptArtifactFindingReader) GetByID(_ context.Context, id string) (*model.Finding, error) {
	r.reads++
	if id != r.row.ID {
		return nil, nil
	}
	copy := r.row
	return &copy, nil
}

type attemptArtifactReceiptReader struct {
	row   model.Artifact
	reads int
}

func (r *attemptArtifactReceiptReader) GetByFindingID(_ context.Context, id string) (*model.Artifact, error) {
	r.reads++
	if id != r.row.FindingID {
		return nil, nil
	}
	copy := r.row
	return &copy, nil
}

func TestAttemptArtifactObservationUsesOwnedHistoryAndRealLocalVerification(t *testing.T) {
	ctx := context.Background()
	task, attempt, step, delegation, action := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	finding, artifact, campaign, historicalRun, occurrenceRun := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	data := rolePipelineJSON(t, map[string]any{"schema_version": 2, "finding_id": finding, "campaign_id": campaign, "run_id": historicalRun, "private": "PRIVATE_INPUT"})
	dir, path := t.TempDir(), "saved/evidence.json"
	if err := artifactio.Write(ctx, dir, path, data); err != nil {
		t.Fatal(err)
	}
	store := &attemptArtifactObservationStore{
		view: contract.View{StopRequested: true, Document: contract.Document{
			Task:        contract.Task{ID: task, State: contract.Cancelled, DeadlineAt: time.Now().Add(-time.Hour)},
			Steps:       map[string]contract.Step{step: {ID: step, Role: "triage"}},
			Delegations: map[string]contract.Delegation{delegation: {ID: delegation, StepID: step, PlanVersion: 1}},
			Actions:     map[string]contract.Action{action: {ID: action, Kind: "reproduce", StepID: step, RequestKey: "original"}},
			Resources:   map[string]contract.Resource{attempt: {ActionID: action, Kind: "reproduction", ResourceID: attempt, RunID: occurrenceRun}},
		}},
		record: contract.ReproductionAttempt{ID: attempt, State: contract.AttemptCancelled, CancelRequested: true,
			Owner:  contract.AttemptOwner{TaskID: task, StepID: step, PlanVersion: 1, DelegationID: delegation, ActionID: action, RequestKey: "original"},
			Source: contract.AttemptSource{FindingID: finding, ArtifactID: artifact, CampaignID: campaign, ArtifactRunID: historicalRun, OccurrenceRunID: occurrenceRun, ArtifactSizeBytes: int64(len(data)), ArtifactSHA256: artifactio.Digest(data)},
		},
	}
	var ownershipErr error
	service, err := autopilot.New(store, func(context.Context) error { return ownershipErr })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := service.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	findings := &attemptArtifactFindingReader{row: model.Finding{ID: finding, CampaignID: campaign, ArtifactID: artifact, RunID: historicalRun, MutationPayload: "PRIVATE_MUTATION"}}
	receipts := &attemptArtifactReceiptReader{row: model.Artifact{ID: artifact, FindingID: finding, State: "READY", FilePath: path, SizeBytes: int64(len(data)), SHA256: artifactio.Digest(data)}}
	ops := operations.NewEphemeral(operations.Config{Findings: findings, Artifacts: receipts, ArtifactDir: dir})
	t.Cleanup(func() {
		if err := ops.Close(ctx); err != nil {
			t.Error(err)
		}
	})
	verifier, err := newAttemptArtifactVerifier(service, ops.FindingService)
	if err != nil {
		t.Fatal(err)
	}
	beforeView, beforeRecord := rolePipelineJSON(t, store.view), rolePipelineJSON(t, store.record)
	first, err := verifier.Verify(ctx, task, attempt)
	if err != nil || first == nil || first.ArtifactRunID != historicalRun || first.ArtifactRunID == occurrenceRun || first.SizeBytes != int64(len(data)) || first.SchemaVersion != 2 {
		t.Fatal(first, err)
	}
	again, err := verifier.Verify(ctx, task, attempt)
	if err != nil || !reflect.DeepEqual(first, again) || findings.reads != 2 || receipts.reads != 2 {
		t.Fatal("observation was cached or changed", again, err, findings.reads, receipts.reads)
	}
	if raw := string(rolePipelineJSON(t, first)); strings.Contains(raw, "PRIVATE") || strings.Contains(raw, "file_path") || strings.Contains(raw, "saved/") {
		t.Fatal("private input escaped metadata", raw)
	}
	assertDeniedWithoutArtifactRead := func(taskID, attemptID string, want error) {
		t.Helper()
		reads := findings.reads
		if got, err := verifier.Verify(ctx, taskID, attemptID); got != nil || !errors.Is(err, want) || findings.reads != reads {
			t.Fatal("unowned history reached artifact storage", got, err, findings.reads)
		}
	}
	assertDeniedWithoutArtifactRead(uuid.NewString(), attempt, contract.ErrNotFound)
	assertDeniedWithoutArtifactRead(task, uuid.NewString(), contract.ErrNotFound)
	resource := store.view.Document.Resources[attempt]
	delete(store.view.Document.Resources, attempt)
	assertDeniedWithoutArtifactRead(task, attempt, contract.ErrPermission)
	store.view.Document.Resources[attempt] = resource
	ownershipErr = errors.New("PRIVATE_DATABASE_ERROR")
	assertDeniedWithoutArtifactRead(task, attempt, contract.ErrOwnership)
	ownershipErr = nil

	// Same-length changes, receipt edits and deletion fail against the original
	// journal source. No successful observation grants later file availability.
	changed := append([]byte(nil), data...)
	changed[len(changed)-2] ^= 1
	if err := os.WriteFile(filepath.Join(dir, path), changed, 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := verifier.Verify(ctx, task, attempt); got != nil || !errors.Is(err, contract.ErrExecutionInputsUnavailable) {
		t.Fatal("changed file accepted", got, err)
	}
	receipts.row.SHA256 = artifactio.Digest(changed)
	if got, err := verifier.Verify(ctx, task, attempt); got != nil || !errors.Is(err, contract.ErrExecutionInputsUnavailable) {
		t.Fatal("live receipt replaced journal digest", got, err)
	}
	receipts.row.SHA256 = store.record.Source.ArtifactSHA256
	if err := os.Remove(filepath.Join(dir, path)); err != nil {
		t.Fatal(err)
	}
	if got, err := verifier.Verify(ctx, task, attempt); got != nil || !errors.Is(err, contract.ErrExecutionInputsUnavailable) {
		t.Fatal("deleted file accepted", got, err)
	}
	if string(beforeView) != string(rolePipelineJSON(t, store.view)) || string(beforeRecord) != string(rolePipelineJSON(t, store.record)) {
		t.Fatal("metadata observation mutated task history")
	}
}
