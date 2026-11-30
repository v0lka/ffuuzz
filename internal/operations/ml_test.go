package operations

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
)

type capabilityMLProvider struct {
	calls   atomic.Int64
	err     error
	started chan struct{}
	release chan struct{}
}

func (p *capabilityMLProvider) Identity(context.Context) (model.EmbeddingIdentity, error) {
	return model.EmbeddingIdentity{Model: "test:latest", Digest: strings.Repeat("a", 64), Dimension: 32}, nil
}
func (p *capabilityMLProvider) Embed(ctx context.Context, texts []string) ([][]float64, error) {
	p.calls.Add(1)
	if p.started != nil {
		close(p.started)
		select {
		case <-p.release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if p.err != nil {
		return nil, p.err
	}
	v := make([]float64, 32)
	v[0] = 1
	return [][]float64{v}, nil
}
func TestMLCapabilitiesProbeCacheOffAndFailure(t *testing.T) {
	for _, scenario := range []string{"disabled", "ready", "failure"} {
		t.Run(scenario, func(t *testing.T) {
			p := &capabilityMLProvider{}
			if scenario == "failure" {
				p.err = errors.New("PRIVATE_PROVIDER_BODY")
			}
			s := NewEphemeral(Config{Embeddings: p, EmbeddingsEnabled: scenario != "disabled"})
			defer func() { _ = s.Close(context.Background()) }()
			a := s.MLCapabilities(context.Background())
			b := s.MLCapabilities(context.Background())
			if a.Embeddings.State != b.Embeddings.State {
				t.Fatal("cache changed")
			}
			want := int64(1)
			if scenario == "disabled" {
				want = 0
			}
			if p.calls.Load() != want || a.Embeddings.Available != (scenario == "ready") || strings.Contains(a.Embeddings.ReasonCode, "PRIVATE") {
				t.Fatal(a, p.calls.Load())
			}
		})
	}
}
func TestMLCapabilityRefreshDoesNotFanOut(t *testing.T) {
	p := &capabilityMLProvider{started: make(chan struct{}), release: make(chan struct{})}
	s := NewEphemeral(Config{Embeddings: p, EmbeddingsEnabled: true})
	defer func() { _ = s.Close(context.Background()) }()
	done := make(chan model.MLCapabilities, 1)
	go func() { done <- s.MLCapabilities(context.Background()) }()
	<-p.started
	for range 8 {
		c := s.MLCapabilities(context.Background())
		if c.Embeddings.Available || c.Embeddings.ReasonCode != "CAPABILITY_CHECK_IN_PROGRESS" {
			t.Fatal(c)
		}
	}
	close(p.release)
	if c := <-done; !c.Embeddings.Available || p.calls.Load() != 1 {
		t.Fatal(c, p.calls.Load())
	}
}

func TestMLProviderFailureDoesNotAppearAsReady(t *testing.T) {
	p := &capabilityMLProvider{err: &ml.ProviderError{Code: "EMBEDDING_RESPONSE_INVALID"}}
	s := NewEphemeral(Config{Embeddings: p, EmbeddingsEnabled: true})
	defer func() { _ = s.Close(context.Background()) }()
	c := s.MLCapabilities(context.Background())
	if c.Embeddings.State != "unavailable" || c.Embeddings.Available || c.Embeddings.ReasonCode != "EMBEDDING_RESPONSE_INVALID" {
		t.Fatal(c)
	}
}

func TestMLSafeArtifactAndReportsRetainScoreWithoutPrivateCriterion(t *testing.T) {
	ctx := context.Background()
	snapshot := operationReportSnapshot()
	snapshot.Findings[0].Type = string(model.FindingEmbedding)
	f := snapshot.Findings[0]
	dir := t.TempDir()
	scoreValue := .9
	score := &model.MLScore{Detector: "embeddings", State: "ready", Score: &scoreValue, Threshold: .25, AlgorithmVersion: ml.EmbeddingVersion, FeatureSchemaVersion: 1, Samples: 3, ScopeSHA256: strings.Repeat("a", 64), InputSHA256: strings.Repeat("b", 64), MeasuredAt: time.Now(), ExpiresAt: time.Now().Add(time.Minute), Model: "test:latest", ModelDigest: strings.Repeat("c", 64), Dimension: 32}
	snapshot.Findings[0].MLScore = score
	index := 0
	payload := model.ArtifactPayload{FindingID: f.ID, CampaignID: snapshot.Campaign.ID, MatchedExchangeIndex: &index, Session: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/candidate"}}}}, MLScore: score, ML: &model.MLCriterion{Control: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Path: "/PRIVATE_CONTROL", Query: "key=PRIVATE_QUERY", Headers: map[string][]string{"Authorization": {"PRIVATE_AUTH"}}}}}}, Score: *score}}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	receipt := model.Artifact{ID: f.ArtifactID, FindingID: f.ID, State: "READY", FilePath: "ml/proof.json", SizeBytes: int64(len(data)), SHA256: artifactio.Digest(data)}
	if err := artifactio.Write(ctx, dir, receipt.FilePath, data); err != nil {
		t.Fatal(err)
	}
	s := NewEphemeral(Config{ArtifactDir: dir, Artifacts: reportArtifactStoreFunc(func(context.Context, string) (*model.Artifact, error) { return &receipt, nil }), Reports: reportStoreFunc(func(context.Context, string) (*model.CampaignReportSnapshot, error) { return &snapshot, nil })})
	defer func() { _ = s.Close(ctx) }()
	preview, err := s.Artifact(ctx, f.ID)
	if err != nil || !preview.Available || preview.Payload.ML != nil || preview.Payload.MLScore == nil {
		t.Fatal(preview, err)
	}
	for _, mode := range []string{"raw", "redacted", "none"} {
		out, err := s.CampaignReport(ctx, CampaignReportInput{CampaignID: snapshot.Campaign.ID, AllowRawArtifacts: true, Options: findingreport.CampaignOptions{Format: "json", ArtifactMode: mode}})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(out.Content, "PRIVATE_") || !strings.Contains(out.Content, "ml_score") || !strings.Contains(out.Content, string(model.FindingEmbedding)) {
			t.Fatal("private criterion leaked or safe score missing", out.Content)
		}
	}
}
