package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

type attemptInputPreparationFixture struct {
	store    *attemptArtifactObservationStore
	service  *autopilot.TaskService
	ops      *operations.Service
	findings *attemptArtifactFindingReader
	receipts *attemptArtifactReceiptReader
	dir      string
}

func newAttemptInputPreparationFixture(t *testing.T) attemptInputPreparationFixture {
	t.Helper()
	task, attempt, record, expected := attemptArtifactFixture()
	step, delegation, action := uuid.NewString(), uuid.NewString(), uuid.NewString()
	index := 0
	session := model.RecordingSession{EntryCount: 1, Entries: []model.Exchange{{Request: model.RequestData{Method: "POST", Path: "/PRIVATE_PATH", Headers: map[string][]string{"Authorization": {"PRIVATE_AUTH"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte("PRIVATE_BODY"))}, Response: model.ResponseData{Status: 500}}}}
	data := rolePipelineJSON(t, model.ArtifactPayload{
		FindingID: expected.FindingID, CampaignID: expected.CampaignID, RunID: expected.ArtifactRunID,
		Target: model.TargetURL{BaseURL: "https://fixture.invalid"}, Session: session,
		FailureCriterion:     model.FailureCriterion{Type: model.FindingServerError, TimeoutMs: 1000, HTTPStatus: 500},
		MatchedExchangeIndex: &index, ServerErrorControlSession: &session, MutationSeed: 9007199254740993,
	})
	record.Source.ArtifactSizeBytes, record.Source.ArtifactSHA256 = int64(len(data)), artifactio.Digest(data)
	record.Owner = contract.AttemptOwner{TaskID: task, StepID: step, PlanVersion: 1, DelegationID: delegation, ActionID: action, RequestKey: "original"}
	store := &attemptArtifactObservationStore{
		record: *record,
		view: contract.View{StopRequested: true, Document: contract.Document{
			Task:        contract.Task{ID: task, State: contract.Cancelled},
			Steps:       map[string]contract.Step{step: {ID: step, Role: "triage"}},
			Delegations: map[string]contract.Delegation{delegation: {ID: delegation, StepID: step, PlanVersion: 1}},
			Actions:     map[string]contract.Action{action: {ID: action, Kind: "reproduce", StepID: step, RequestKey: "original"}},
			Resources:   map[string]contract.Resource{attempt: {ActionID: action, Kind: "reproduction", ResourceID: attempt, RunID: record.Source.OccurrenceRunID}},
		}},
	}
	service, err := autopilot.New(store, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := service.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	dir, path := t.TempDir(), "saved/input.json"
	if err := artifactio.Write(context.Background(), dir, path, data); err != nil {
		t.Fatal(err)
	}
	findings := &attemptArtifactFindingReader{row: model.Finding{ID: expected.FindingID, ArtifactID: expected.ArtifactID, CampaignID: expected.CampaignID, RunID: expected.ArtifactRunID, Type: model.FindingServerError}}
	receipts := &attemptArtifactReceiptReader{row: model.Artifact{ID: expected.ArtifactID, FindingID: expected.FindingID, State: "READY", FilePath: path, SizeBytes: int64(len(data)), SHA256: artifactio.Digest(data)}}
	ops := operations.NewEphemeral(operations.Config{Findings: findings, Artifacts: receipts, ArtifactDir: dir})
	t.Cleanup(func() {
		if err := ops.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	return attemptInputPreparationFixture{store: store, service: service, ops: ops, findings: findings, receipts: receipts, dir: dir}
}

func TestAttemptInputPreparationSealsOwnedHistoricalInputWithoutWrites(t *testing.T) {
	f := newAttemptInputPreparationFixture(t)
	p, err := newAttemptArtifactPreparer(f.service, f.ops.FindingService)
	if err != nil {
		t.Fatal(err)
	}
	task, attempt := f.store.record.Owner.TaskID, f.store.record.ID
	beforeView, beforeRecord := rolePipelineJSON(t, f.store.view), rolePipelineJSON(t, f.store.record)
	input, err := p.Prepare(context.Background(), task, attempt)
	if err != nil || input == nil || input.artifact == nil {
		t.Fatal(input, err)
	}
	metadata := input.Metadata()
	if metadata.TaskID != task || metadata.AttemptID != attempt || metadata.Artifact.ArtifactRunID != f.store.record.Source.ArtifactRunID || metadata.Artifact.ArtifactRunID == f.store.record.Source.OccurrenceRunID || f.findings.reads != 1 || f.receipts.reads != 1 {
		t.Fatal("source ownership or single-read preparation lost", metadata, f.findings.reads, f.receipts.reads)
	}
	copy := input.Metadata()
	copy.TaskID, copy.Artifact.SHA256 = "changed", "changed"
	if input.Metadata() != metadata {
		t.Fatal("caller changed sealed metadata")
	}
	for _, value := range []any{input, *input} {
		for _, format := range []string{"%v", "%+v", "%#v", "%s", "%d", "%x"} {
			if got := fmt.Sprintf(format, value); strings.Contains(got, "PRIVATE") || strings.Contains(got, "session") || strings.Contains(got, "saved/") {
				t.Fatal("private prepared input escaped formatting", got)
			}
		}
		data, err := json.Marshal(value)
		if err != nil || strings.Contains(string(data), "PRIVATE") || strings.Contains(string(data), "session") || strings.Contains(string(data), "file_path") {
			t.Fatal("private prepared input escaped JSON", string(data), err)
		}
	}
	if err := os.Remove(filepath.Join(f.dir, f.receipts.row.FilePath)); err != nil {
		t.Fatal(err)
	}
	if input.Metadata() != metadata || input.artifact.Metadata() != metadata.Artifact {
		t.Fatal("prepared result depended on later file availability")
	}
	if got, err := p.Prepare(context.Background(), task, attempt); got != nil || !errors.Is(err, contract.ErrExecutionInputsUnavailable) {
		t.Fatal("deleted file or old prepared result substituted", got, err)
	}
	if string(beforeView) != string(rolePipelineJSON(t, f.store.view)) || string(beforeRecord) != string(rolePipelineJSON(t, f.store.record)) {
		t.Fatal("preparation changed journal history")
	}
}

type attemptInputPreparationFunc func(context.Context, operations.ArtifactVerificationRequest) (*operations.PreparedFindingArtifact, error)

func (f attemptInputPreparationFunc) PrepareFindingArtifact(ctx context.Context, expected operations.ArtifactVerificationRequest) (*operations.PreparedFindingArtifact, error) {
	return f(ctx, expected)
}

func TestAttemptInputPreparationRejectsUnavailableLegacyAndUnownedSources(t *testing.T) {
	for _, test := range []struct {
		name   string
		mutate func(*contract.ReproductionAttempt)
		want   error
	}{
		{"legacy", func(r *contract.ReproductionAttempt) { r.Source.ArtifactSizeBytes = 0 }, contract.ErrExecutionInputsUnavailable},
		{"foreign", func(r *contract.ReproductionAttempt) { r.Owner.TaskID = r.Source.CampaignID }, contract.ErrPermission},
		{"wrong attempt", func(r *contract.ReproductionAttempt) { r.ID = r.Source.FindingID }, contract.ErrPermission},
	} {
		t.Run(test.name, func(t *testing.T) {
			task, attempt, record, _ := attemptArtifactFixture()
			test.mutate(record)
			p, err := newAttemptArtifactPreparer(attemptArtifactJournalFunc(func(context.Context, string, string) (*contract.ReproductionAttempt, error) { return record, nil }), attemptInputPreparationFunc(func(context.Context, operations.ArtifactVerificationRequest) (*operations.PreparedFindingArtifact, error) {
				t.Fatal("invalid source reached private artifact preparation")
				return nil, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			if input, err := p.Prepare(context.Background(), task, attempt); input != nil || err != test.want {
				t.Fatal(input, err)
			}
		})
	}
}

func TestAttemptInputPreparationRejectsSubstitutionAndPreservesCancellation(t *testing.T) {
	f := newAttemptInputPreparationFixture(t)
	record := f.store.record
	expected, err := attemptArtifactExpectation(context.Background(), f.service, record.Owner.TaskID, record.ID)
	if err != nil {
		t.Fatal(err)
	}
	prepared, err := f.ops.PrepareFindingArtifact(context.Background(), *expected)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"substitution", "nil", "error", "cancelled", "deadline", "cancel during preparation"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			journalRecord := record
			if mode == "substitution" {
				journalRecord.Source.ArtifactSHA256 = strings.Repeat("a", 64)
			}
			p, err := newAttemptArtifactPreparer(attemptArtifactJournalFunc(func(context.Context, string, string) (*contract.ReproductionAttempt, error) {
				return &journalRecord, nil
			}), attemptInputPreparationFunc(func(context.Context, operations.ArtifactVerificationRequest) (*operations.PreparedFindingArtifact, error) {
				switch mode {
				case "nil":
					return nil, nil
				case "error":
					return prepared, errors.New("PRIVATE_STORAGE_PATH")
				case "cancelled":
					return prepared, fmt.Errorf("PRIVATE_PATH: %w", context.Canceled)
				case "deadline":
					return prepared, fmt.Errorf("PRIVATE_PATH: %w", context.DeadlineExceeded)
				case "cancel during preparation":
					cancel()
				}
				return prepared, nil
			}))
			if err != nil {
				t.Fatal(err)
			}
			want := contract.ErrExecutionInputsUnavailable
			switch mode {
			case "cancelled", "cancel during preparation":
				want = context.Canceled
			case "deadline":
				want = context.DeadlineExceeded
			}
			if input, err := p.Prepare(ctx, record.Owner.TaskID, record.ID); input != nil || err != want {
				t.Fatal("partial/substituted input escaped", input, err)
			}
		})
	}
}
