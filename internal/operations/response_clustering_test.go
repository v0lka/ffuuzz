package operations

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

type clusterFixtureStore struct {
	CampaignStore
	FindingStore
	ArtifactStore
	ResponseClusterStore
	campaign  string
	findings  []model.Finding
	artifacts map[string]model.Artifact
	run       *model.ResponseClusterRun
	items     []model.ResponseClusterItem
	root      string
}

// Small adapters keep the fixture's campaign and finding lookups distinct.
type clusterCampaign struct {
	CampaignStore
	id string
}

func (s clusterCampaign) GetByID(context.Context, string) (*model.Campaign, error) {
	return &model.Campaign{ID: s.id}, nil
}
func (s *clusterFixtureStore) GetByID(_ context.Context, id string) (*model.Finding, error) {
	for _, f := range s.findings {
		if f.ID == id {
			return &f, nil
		}
	}
	return nil, nil
}
func (s *clusterFixtureStore) ListAll(context.Context, string, string, string, *time.Time, int, int) ([]model.Finding, error) {
	return s.findings, nil
}
func (s *clusterFixtureStore) GetByFindingID(_ context.Context, id string) (*model.Artifact, error) {
	a, ok := s.artifacts[id]
	if !ok {
		return nil, nil
	}
	return &a, nil
}
func (s *clusterFixtureStore) SaveResponseClusters(_ context.Context, r model.ResponseClusterRun, i []model.ResponseClusterItem) error {
	s.run = &r
	s.items = i
	return nil
}
func (s *clusterFixtureStore) GetResponseCluster(context.Context, string) (*model.ResponseClusterRun, error) {
	return s.run, nil
}

func newClusterFixture(t *testing.T, bodies []string) (*Service, *clusterFixtureStore) {
	t.Helper()
	f := &clusterFixtureStore{campaign: uuid.NewString(), artifacts: map[string]model.Artifact{}, root: t.TempDir()}
	for _, body := range bodies {
		id := uuid.NewString()
		f.findings = append(f.findings, model.Finding{ID: id, CampaignID: f.campaign, Type: model.FindingServerError})
		p := model.ArtifactPayload{FindingID: id, CampaignID: f.campaign, Session: model.RecordingSession{Entries: []model.Exchange{{Response: model.ResponseData{Status: 500, Headers: map[string][]string{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(body))}}}}}
		f.write(t, id, p)
	}
	s := NewEphemeral(Config{Campaigns: clusterCampaign{id: f.campaign}, Findings: f, Artifacts: f, ArtifactDir: f.root, ResponseClusters: f})
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return s, f
}
func (f *clusterFixtureStore) write(t *testing.T, id string, p model.ArtifactPayload) {
	t.Helper()
	b, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	name := id + ".json"
	if err := os.WriteFile(filepath.Join(f.root, name), b, 0600); err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256(b)
	f.artifacts[id] = model.Artifact{ID: uuid.NewString(), FindingID: id, FilePath: name, State: "READY", SizeBytes: int64(len(b)), SHA256: hex.EncodeToString(h[:])}
}
func (f *clusterFixtureStore) payload(t *testing.T, id string) model.ArtifactPayload {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.root, f.artifacts[id].FilePath))
	if err != nil {
		t.Fatal(err)
	}
	var p model.ArtifactPayload
	if err := json.Unmarshal(b, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLocalClusteringCanonicalSelectionPrivacyAndNoMetadataGrouping(t *testing.T) {
	s, f := newClusterFixture(t, []string{`{"message":"catalog product stock available SECRET_ALPHA"}`, `{"message":"catalog product stock available SECRET_ALPHA"}`, `{"message":"database query refused SECRET_BETA"}`, `{"message":"database query refused SECRET_BETA"}`})
	ids := []string{}
	for _, row := range f.findings {
		ids = append(ids, row.ID)
	}
	zero := int64(0)
	a, err := s.ClusterResponses(context.Background(), f.campaign, model.ResponseClusterInput{FindingIDs: ids, Clusters: 2, Seed: &zero})
	if err != nil {
		t.Fatal(err)
	}
	first := append([]model.ResponseClusterItem(nil), f.items...)
	ids[0], ids[3] = ids[3], ids[0]
	b, err := s.ClusterResponses(context.Background(), f.campaign, model.ResponseClusterInput{FindingIDs: ids, Clusters: 2, Seed: &zero})
	if err != nil {
		t.Fatal(err)
	}
	if a.Status != "completed" || a.Clustered != 4 || a.EffectiveClusters != 2 || a.Seed != 0 || a.InputSHA256 != b.InputSHA256 || !reflect.DeepEqual(first, f.items) {
		t.Fatal(a, b)
	}
	assigned := map[string]int{}
	for _, i := range f.items {
		assigned[i.FindingID] = *i.ClusterID
	}
	if assigned[f.findings[0].ID] != assigned[f.findings[1].ID] || assigned[f.findings[2].ID] != assigned[f.findings[3].ID] || assigned[f.findings[0].ID] == assigned[f.findings[2].ID] {
		t.Fatal("grouped metadata instead of response templates")
	}
	data, _ := json.Marshal(struct {
		Run   any
		Items any
	}{f.run, f.items})
	for _, secret := range []string{"SECRET_ALPHA", "SECRET_BETA", "catalog", "database", "message", "body_b64"} {
		if strings.Contains(string(data), secret) {
			t.Fatal("private text in snapshot", secret)
		}
	}
}

func TestClusterObservationStatesAndPublicationChecks(t *testing.T) {
	for _, tc := range []struct {
		name, state, code string
		change            func(*model.ArtifactPayload, *model.Artifact)
	}{
		{"truncated", "truncated", "BODY_TRUNCATED", func(p *model.ArtifactPayload, _ *model.Artifact) { p.Session.Entries[0].Response.BodyTruncated = true }},
		{"large_body", "truncated", "BODY_SIZE_LIMIT", func(p *model.ArtifactPayload, _ *model.Artifact) {
			p.Session.Entries[0].Response.BodyB64 = base64.StdEncoding.EncodeToString(make([]byte, 16385))
		}},
		{"binary", "unsupported", "NON_TEXT_BODY", func(p *model.ArtifactPayload, _ *model.Artifact) { p.Session.Entries[0].Response.BodyB64 = "AAEC" }},
		{"empty", "insufficient_data", "EMPTY_BODY", func(p *model.ArtifactPayload, _ *model.Artifact) { p.Session.Entries[0].Response.BodyB64 = "" }},
		{"bad_encoding", "unsupported", "INVALID_BODY_ENCODING", func(p *model.ArtifactPayload, _ *model.Artifact) { p.Session.Entries[0].Response.BodyB64 = "!" }},
		{"missing_response", "missing", "RESPONSE_MISSING", func(p *model.ArtifactPayload, _ *model.Artifact) { p.Session.Entries[0].Response.Status = 0 }},
		{"foreign_payload", "unavailable", "ARTIFACT_IDENTITY_MISMATCH", func(p *model.ArtifactPayload, _ *model.Artifact) { p.FindingID = uuid.NewString() }},
		{"minimized", "unsupported", "MINIMIZED_RESPONSE_UNAVAILABLE", func(p *model.ArtifactPayload, _ *model.Artifact) {
			p.Minimization = &model.MinimizationRecord{Info: &model.MinimizationInfo{Changed: true}}
		}},
		{"digest", "unavailable", "ARTIFACT_UNAVAILABLE", func(_ *model.ArtifactPayload, a *model.Artifact) { a.SHA256 = strings.Repeat("0", 64) }},
		{"pending", "unavailable", "ARTIFACT_UNVERIFIED", func(_ *model.ArtifactPayload, a *model.Artifact) { a.State = "PENDING" }},
		{"legacy", "unavailable", "ARTIFACT_UNVERIFIED", func(_ *model.ArtifactPayload, a *model.Artifact) { a.SizeBytes = 0 }},
		{"foreign_row", "unavailable", "ARTIFACT_IDENTITY_MISMATCH", func(_ *model.ArtifactPayload, a *model.Artifact) { a.FindingID = uuid.NewString() }},
		{"path", "unavailable", "ARTIFACT_UNAVAILABLE", func(_ *model.ArtifactPayload, a *model.Artifact) { a.FilePath = "../CANARY_SECRET" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newClusterFixture(t, []string{"words words"})
			id := f.findings[0].ID
			p := f.payload(t, id)
			dummy := model.Artifact{}
			tc.change(&p, &dummy)
			f.write(t, id, p)
			a := f.artifacts[id]
			tc.change(&p, &a)
			f.artifacts[id] = a
			r, err := s.ClusterResponses(context.Background(), f.campaign, model.ResponseClusterInput{})
			if err != nil {
				t.Fatal(err)
			}
			if r.Status != "insufficient_data" || len(f.items) != 1 || f.items[0].State != tc.state || f.items[0].ReasonCode != tc.code {
				t.Fatal(r, f.items)
			}
		})
	}
}

func TestClusteringMatchedIndexBeyondPreviewAndFailClosedSelection(t *testing.T) {
	s, f := newClusterFixture(t, []string{"first response"})
	id := f.findings[0].ID
	p := f.payload(t, id)
	p.Session.Entries = make([]model.Exchange, 12)
	index := 11
	p.MatchedExchangeIndex = &index
	p.Session.Entries[index].Response = model.ResponseData{Status: 200, BodyB64: base64.StdEncoding.EncodeToString([]byte("only real matched response"))}
	f.write(t, id, p)
	_, err := s.ClusterResponses(context.Background(), f.campaign, model.ResponseClusterInput{})
	if err != nil || f.items[0].ExchangeIndex == nil || *f.items[0].ExchangeIndex != 11 || f.items[0].ReasonCode != "TOO_FEW_RESPONSES" {
		t.Fatal(f.items, err)
	}
	f.run = nil
	for _, ids := range [][]string{{id, id}, {uuid.NewString()}, {strings.ToUpper(id), id}} {
		if _, err := s.ClusterResponses(context.Background(), f.campaign, model.ResponseClusterInput{FindingIDs: ids}); err == nil || f.run != nil {
			t.Fatal("invalid selection persisted", err)
		}
	}
	f.findings = make([]model.Finding, 201)
	if _, err := s.ClusterResponses(context.Background(), f.campaign, model.ResponseClusterInput{}); PublicError(err).Code != "SELECTION_TOO_LARGE" {
		t.Fatal(err)
	}
}

// Cancellation frees admission and cannot publish a partial completed snapshot.
func TestClusterAdmissionCancellationAndPhysicalBudget(t *testing.T) {
	s, f := newClusterFixture(t, []string{"local response"})
	entered := make(chan struct{})
	s.LearningService.cfg.Artifacts = reportArtifactStoreFunc(func(ctx context.Context, _ string) (*model.Artifact, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := s.ClusterResponses(ctx, f.campaign, model.ResponseClusterInput{}); done <- err }()
	<-entered
	if _, err := s.ClusterResponses(context.Background(), f.campaign, model.ResponseClusterInput{}); PublicError(err).Code != "CLUSTERING_BUSY" {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; err != context.Canceled || f.run != nil {
		t.Fatal("partial snapshot", err)
	}
	s.LearningService.cfg.Artifacts = f
	readBytes := int64(clusterReadBytes)
	item, body, err := s.clusterObservation(context.Background(), &f.findings[0], &readBytes)
	if err != nil || body != nil || item.ReasonCode != "READ_BUDGET" || readBytes != clusterReadBytes {
		t.Fatal(item, err)
	}
	// The declared size is positive but intentionally false; no body is used.
	id := f.findings[0].ID
	a := f.artifacts[id]
	a.SizeBytes = 1
	f.artifacts[id] = a
	readBytes = 0
	item, body, err = s.clusterObservation(context.Background(), &f.findings[0], &readBytes)
	if err != nil || body != nil || item.ReasonCode != "ARTIFACT_UNAVAILABLE" || readBytes != 2 {
		t.Fatal(item, readBytes, err)
	}
}
