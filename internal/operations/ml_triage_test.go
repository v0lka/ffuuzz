package operations

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

// The adapter records publication while allowing storage to block on cancellation.
type triageFixtureStore struct {
	MLTriageStore
	snapshot func(context.Context) ([]model.FindingReview, error)
	stored   *model.MLTriageStoredModel
	models   int
	runs     int
	items    []model.MLTriageRunItem
}

func (f *triageFixtureStore) TriageTrainingSnapshot(ctx context.Context, _ []string, _ int) ([]model.FindingReview, error) {
	return f.snapshot(ctx)
}
func (f *triageFixtureStore) SaveTriageModel(_ context.Context, m model.MLTriageStoredModel) (*model.MLTriageModelRecord, error) {
	f.models++
	f.stored = &m
	return &m.Record, nil
}
func (f *triageFixtureStore) GetTriageModel(context.Context, string) (*model.MLTriageStoredModel, error) {
	return f.stored, nil
}
func (f *triageFixtureStore) SaveTriageRun(_ context.Context, r model.MLTriageRun, items []model.MLTriageRunItem) (*model.MLTriageRun, error) {
	f.runs++
	f.items = items
	return &r, nil
}

func newTriageFixture(t *testing.T) (*Service, *clusterFixtureStore, *triageFixtureStore) {
	t.Helper()
	s, evidence := newClusterFixture(t, []string{"synthetic response"})
	f := &triageFixtureStore{snapshot: func(context.Context) ([]model.FindingReview, error) { return nil, nil }}
	s.LearningService.cfg.MLTriage = f
	if _, err := s.TrainMLTriage(context.Background(), evidence.campaign, model.MLTriageTrainingInput{}); err != nil {
		t.Fatal(err)
	}
	return s, evidence, f
}

// Training and inference share admission; cancelled work never publishes a model.
func TestMLTriageAdmissionCancellationAndShutdown(t *testing.T) {
	s, evidence, f := newTriageFixture(t)
	for _, shutdown := range []bool{false, true} {
		entered := make(chan struct{})
		f.snapshot = func(ctx context.Context) ([]model.FindingReview, error) {
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { _, err := s.TrainMLTriage(ctx, evidence.campaign, model.MLTriageTrainingInput{}); done <- err }()
		<-entered
		_, err := s.RunMLTriage(context.Background(), evidence.campaign, model.MLTriageRunInput{ModelID: f.stored.Record.ID})
		if PublicError(err).Code != "ML_TRIAGE_BUSY" {
			t.Fatal(err)
		}
		if shutdown {
			closeCtx, finish := context.WithTimeout(context.Background(), time.Second)
			err = s.Close(closeCtx)
			finish()
			if err != nil {
				t.Fatal(err)
			}
		} else {
			cancel()
		}
		if err = <-done; !errors.Is(err, context.Canceled) || f.models != 1 || f.runs != 0 {
			t.Fatal("cancelled work published advice", err, f.models, f.runs)
		}
		cancel()
	}
}

// Limits reject the whole request rather than silently training or scoring a prefix.
func TestMLTriageSelectionAndDatasetLimits(t *testing.T) {
	s, evidence, f := newTriageFixture(t)
	f.snapshot = func(context.Context) ([]model.FindingReview, error) {
		return make([]model.FindingReview, maxTriageExamples+1), nil
	}
	if _, err := s.TrainMLTriage(context.Background(), evidence.campaign, model.MLTriageTrainingInput{}); PublicError(err).Code != "DATASET_TOO_LARGE" {
		t.Fatal(err)
	}
	evidence.findings = make([]model.Finding, maxTriageFindings+1)
	in := model.MLTriageRunInput{ModelID: f.stored.Record.ID}
	if _, err := s.RunMLTriage(context.Background(), evidence.campaign, in); PublicError(err).Code != "SELECTION_TOO_LARGE" {
		t.Fatal(err)
	}
	in.FindingIDs = []string{uuid.NewString()}
	if _, err := s.RunMLTriage(context.Background(), evidence.campaign, in); PublicError(err).Code != "INVALID_SELECTION" {
		t.Fatal(err)
	}
	if f.models != 1 || f.runs != 0 {
		t.Fatal("invalid input persisted", f.models, f.runs)
	}
}

// Evidence excluded by integrity checks remains visible with an explicit reason.
func TestMLTriageEvidenceIntegrityAndBudget(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		change       func(*clusterFixtureStore, string)
	}{
		{"missing", "ARTIFACT_MISSING", func(f *clusterFixtureStore, id string) { delete(f.artifacts, id) }},
		{"pending", "ARTIFACT_UNVERIFIED", func(f *clusterFixtureStore, id string) {
			a := f.artifacts[id]
			a.State = "PENDING"
			f.artifacts[id] = a
		}},
		{"identity", "ARTIFACT_IDENTITY_MISMATCH", func(f *clusterFixtureStore, id string) {
			a := f.artifacts[id]
			a.FindingID = uuid.NewString()
			f.artifacts[id] = a
		}},
		{"escape", "ARTIFACT_UNAVAILABLE", func(f *clusterFixtureStore, id string) {
			a := f.artifacts[id]
			a.FilePath = "../private"
			f.artifacts[id] = a
		}},
		{"size", "ARTIFACT_UNAVAILABLE", func(f *clusterFixtureStore, id string) { a := f.artifacts[id]; a.SizeBytes = 1; f.artifacts[id] = a }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, evidence, f := newTriageFixture(t)
			tc.change(evidence, evidence.findings[0].ID)
			r, err := s.RunMLTriage(context.Background(), evidence.campaign, model.MLTriageRunInput{ModelID: f.stored.Record.ID})
			if err != nil || r.Scored != 0 || len(f.items) != 1 || f.items[0].ReasonCode != tc.reason || f.items[0].State != "unavailable" {
				t.Fatal(r, f.items, err)
			}
		})
	}
	s, evidence, _ := newTriageFixture(t)
	used := int64(clusterReadBytes)
	if _, code, err := s.triageRunEvidence(context.Background(), &evidence.findings[0], &used); err != nil || code != "READ_BUDGET" || used != clusterReadBytes {
		t.Fatal(code, used, err)
	}
}

// A forged receipt or provenance snapshot cannot supply false training membership.
func TestMLTriageStoredSnapshotBinding(t *testing.T) {
	s, evidence, f := newTriageFixture(t)
	f.stored.Record.Summary.Samples.InputExamples++
	if _, err := s.RunMLTriage(context.Background(), evidence.campaign, model.MLTriageRunInput{ModelID: f.stored.Record.ID}); PublicError(err).Code != "INVALID_MODEL" {
		t.Fatal(err)
	}
	fit, err := ml.UnmarshalTriageModel(f.stored.ModelJSON)
	if err != nil {
		t.Fatal(err)
	}
	f.stored.Record.Summary = ml.TriageSummary(fit)
	f.stored.SamplesJSON = json.RawMessage(`[{"source":"model"}]`)
	if _, err = s.RunMLTriage(context.Background(), evidence.campaign, model.MLTriageRunInput{ModelID: f.stored.Record.ID}); PublicError(err).Code != "INVALID_MODEL" || f.runs != 0 {
		t.Fatal(err)
	}
}
