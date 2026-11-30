package operations

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/model"
)

type identityFindingStore struct {
	FindingStore
	ids []string
}

func (s *identityFindingStore) GetByID(_ context.Context, id string) (*model.Finding, error) {
	s.ids = append(s.ids, id)
	return &model.Finding{ID: id, CampaignID: canonicalCampaignID}, nil
}
func (s *identityFindingStore) EnqueueReproduce(_ context.Context, id string, _ int) (*model.ReproductionAttempt, error) {
	s.ids = append(s.ids, id)
	return &model.ReproductionAttempt{}, nil
}

type identityHistoryStore struct {
	AnalysisStore
	ids []string
}

func (s *identityHistoryStore) GetAnalysis(_ context.Context, finding, analysis string) (*model.AnalysisRun, error) {
	s.ids = append(s.ids, finding, analysis)
	return &model.AnalysisRun{ID: analysis, FindingID: finding}, nil
}
func (s *identityHistoryStore) ListAnalyses(_ context.Context, id string, _, _ int) ([]model.AnalysisRun, error) {
	s.ids = append(s.ids, id)
	return nil, nil
}

// Aliases must remain canonical through secondary history and enqueue accesses.
func TestFindingBoundariesNormalizeUUIDAliases(t *testing.T) {
	for _, alias := range []string{strings.ToUpper(canonicalCampaignID), "urn:uuid:" + canonicalCampaignID, "{" + canonicalCampaignID + "}", strings.ReplaceAll(canonicalCampaignID, "-", "")} {
		t.Run(alias, func(t *testing.T) {
			findings, history := &identityFindingStore{}, &identityHistoryStore{}
			var artifactID string
			s := NewEphemeral(Config{Findings: findings, AnalysisHistory: history, Artifacts: reportArtifactStoreFunc(func(_ context.Context, id string) (*model.Artifact, error) {
				artifactID = id
				return &model.Artifact{}, nil
			})})
			defer func() { _ = s.Close(context.Background()) }()
			ctx := context.Background()
			if _, err := s.Finding(ctx, alias); err != nil {
				t.Fatal(err)
			}
			if id, err := s.Reproduce(ctx, alias, 1); err != nil || id != canonicalCampaignID {
				t.Fatal(id, err)
			}
			if _, err := s.FindingArtifact(ctx, alias); err != nil || artifactID != canonicalCampaignID {
				t.Fatal(artifactID, err)
			}
			if _, err := s.AnalysisInput(ctx, alias, alias); err != nil {
				t.Fatal(err)
			}
			if _, err := s.Analyses(ctx, alias, 1, 0); err != nil {
				t.Fatal(err)
			}
			for _, id := range append(findings.ids, history.ids...) {
				if id != canonicalCampaignID {
					t.Fatalf("raw alias reached storage: %q", id)
				}
			}
			if _, err := s.Finding(ctx, "invalid"); PublicError(err).Code != "INVALID_ID" {
				t.Fatal(err)
			}
		})
	}
}

// Execution normalizes its schema while receipt identity retains original arguments.
func TestGRPCReplayCanonicalExecutionPreservesReceiptIdentity(t *testing.T) {
	in := grpcAction()
	in.Request.SchemaID = "urn:uuid:" + canonicalCampaignID
	var calls atomic.Int32
	store := &schemaStoreFake{rows: map[string]model.GRPCSchema{canonicalCampaignID: {ID: canonicalCampaignID}}}
	s := NewEphemeral(Config{GRPCSchemas: store, GRPCReplayer: grpcRunnerFake{run: func(context.Context) (*model.GRPCReplayResult, error) {
		calls.Add(1)
		return &model.GRPCReplayResult{Exchange: model.GRPCExchange{SchemaID: canonicalCampaignID}}, nil
	}}})
	defer func() { _ = s.Close(context.Background()) }()
	ctx := context.Background()
	if view, err := s.GRPCSchema(ctx, in.Request.SchemaID, 1, 0); err != nil || view.ID != canonicalCampaignID {
		t.Fatal(view, err)
	}
	receipt, err := s.StartGRPCReplay(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if done := awaitGRPCOperation(t, s, receipt.ID); done.Status != "COMPLETED" {
		t.Fatal(done)
	}
	if again, err := s.StartGRPCReplay(ctx, in); err != nil || again.ID != receipt.ID {
		t.Fatal(again, err)
	}
	changed := in
	changed.Request.SchemaID = canonicalCampaignID
	if _, err := s.StartGRPCReplay(ctx, changed); PublicError(err).Code != "IDEMPOTENCY_CONFLICT" {
		t.Fatal("original receipt semantics changed", err)
	}
	if calls.Load() != 1 {
		t.Fatal("retry repeated target traffic", calls.Load())
	}
}
