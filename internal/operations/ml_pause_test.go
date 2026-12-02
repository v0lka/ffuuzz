package operations

import (
	"context"
	"testing"

	"ffuuzz/internal/model"
)

type pausedCampaignStore struct{ CampaignStore }

func (pausedCampaignStore) GetByID(ctx context.Context, id string) (*model.Campaign, error) {
	c, err := (actionCampaignStore{}).GetByID(ctx, id)
	c.Config.ML.IsolationForest.Enabled = true
	return c, err
}

type pausedFindingStore struct{ FindingStore }

func (pausedFindingStore) GetByID(_ context.Context, id string) (*model.Finding, error) {
	return &model.Finding{ID: id, Type: model.FindingEmbedding}, nil
}

// Any enqueue path would reach the nil embedded interface and fail this test.
func TestPausedMLReproductionKeepsHistoricalFindingReadable(t *testing.T) {
	s := NewEphemeral(Config{MLPaused: true, Findings: pausedFindingStore{}})
	defer func() { _ = s.Close(context.Background()) }()
	id := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	finding, err := s.Finding(context.Background(), id)
	if err != nil || finding == nil || finding.Type != model.FindingEmbedding {
		t.Fatal("historical ML finding became unreadable", err)
	}
	if _, err := s.Reproduce(context.Background(), id, 3); err == nil || PublicError(err).Code != "ML_PAUSED" {
		t.Fatal("paused ML reached an enqueue operation", err)
	}
}

// Paused execution rejects old settings and every new ML job without probing a model.
func TestPausedMLBlocksExecutionAndProviderProbes(t *testing.T) {
	p := &capabilityMLProvider{}
	runner := &commandRunner{}
	s := NewEphemeral(Config{MLPaused: true, Embeddings: p, EmbeddingsEnabled: true, Campaigns: pausedCampaignStore{}, Runner: runner})
	defer func() { _ = s.Close(context.Background()) }()
	c := s.MLCapabilities(context.Background())
	if !c.Paused || c.ReasonCode != "ML_PAUSED" || c.IsolationForest.Available || c.Embeddings.Available || c.Embeddings.Enabled || p.calls.Load() != 0 {
		t.Fatal("paused capability check performed inference or advertised availability")
	}
	startErr := s.startCampaign(context.Background(), canonicalCampaignID)
	_, trainErr := s.TrainMLTriage(context.Background(), "invalid", model.MLTriageTrainingInput{})
	_, rankErr := s.RunMLTriage(context.Background(), "invalid", model.MLTriageRunInput{})
	_, clusterErr := s.ClusterResponses(context.Background(), "invalid", model.ResponseClusterInput{})
	_, createErr := s.prepareCampaign(context.Background(), CreateCampaignInput{Config: model.CampaignConfig{ML: model.MLConfig{IsolationForest: model.IsolationConfig{Enabled: true}}}}, nil)
	for _, err := range []error{startErr, trainErr, rankErr, clusterErr, createErr} {
		if err == nil || PublicError(err).Code != "ML_PAUSED" || PublicError(err).Kind != KindConflict {
			t.Fatal("paused work reached a runner or store", err)
		}
	}
	if runner.started != 0 || p.calls.Load() != 0 {
		t.Fatal("paused work started")
	}
}
