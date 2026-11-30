package operations

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/model"
)

type evidenceSourceFindingStore struct {
	FindingStore
	get func(context.Context, string) (*model.Finding, error)
}

func (s evidenceSourceFindingStore) GetByID(ctx context.Context, id string) (*model.Finding, error) {
	return s.get(ctx, id)
}

func evidenceSourceFixture(t *testing.T) (model.Finding, model.ArtifactPayload) {
	t.Helper()
	f := model.Finding{ID: uuid.NewString(), CampaignID: uuid.NewString(), RunID: uuid.NewString(), ArtifactID: uuid.NewString(), Type: model.FindingServerError, Status: model.FindingConfirmed, Endpoint: "/PRIVATE_PATH", MutationPayload: "PRIVATE_MUTATION", Method: "POST"}
	p := model.ArtifactPayload{SchemaVersion: 2, FindingID: f.ID, CampaignID: f.CampaignID, RunID: f.RunID, MatchedExchangeIndex: new(int), Target: model.TargetURL{BaseURL: "https://PRIVATE_HOST"}, Session: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "POST", Path: "/PRIVATE_PATH", Query: "token=PRIVATE_QUERY", Headers: map[string][]string{"Authorization": {"PRIVATE_CREDENTIAL"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"private":"PRIVATE_BODY"}`))}, Response: model.ResponseData{Status: 500, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"message":"PRIVATE_RESPONSE"}`))}}}}}
	return f, p
}

func TestCaptureFindingEvidenceUsesOneVerifiedSourceAndNoRawProjection(t *testing.T) {
	f, payload := evidenceSourceFixture(t)
	dir := t.TempDir()
	raw, _ := json.Marshal(payload)
	a := model.Artifact{ID: f.ArtifactID, FindingID: f.ID, State: "READY", SHA256: artifactio.Digest(raw), SizeBytes: int64(len(raw)), FilePath: "PRIVATE_DIRECTORY/evidence.json"}
	if err := artifactio.Write(context.Background(), dir, a.FilePath, raw); err != nil {
		t.Fatal(err)
	}
	findingReads, artifactReads := 0, 0
	s := NewEphemeral(Config{ArtifactDir: dir, Findings: evidenceSourceFindingStore{get: func(_ context.Context, id string) (*model.Finding, error) {
		findingReads++
		if id != f.ID {
			t.Fatal("wrong finding")
		}
		copy := f
		return &copy, nil
	}}, Artifacts: reportArtifactStoreFunc(func(_ context.Context, id string) (*model.Artifact, error) {
		artifactReads++
		if id != f.ID {
			t.Fatal("wrong artifact source")
		}
		copy := a
		return &copy, nil
	})})
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	source, err := s.CaptureFindingEvidence(context.Background(), f.ID, 4<<20)
	if err != nil || source.State != "ready" || source.ArtifactRunID != f.RunID || source.ArtifactSizeBytes != int64(len(raw)) || findingReads != 1 || artifactReads != 1 {
		t.Fatal(source, err, findingReads, artifactReads)
	}
	projection, _ := json.Marshal(source.Evidence)
	if strings.Contains(string(projection), "PRIVATE") || strings.Contains(string(projection), payload.Session.Entries[0].Request.BodyB64) {
		t.Fatal("raw input escaped evidence", string(projection))
	}
	wholeProjection, _ := json.Marshal(source)
	if strings.Contains(string(wholeProjection), "PRIVATE") || strings.Contains(string(wholeProjection), "artifact_size_bytes") {
		t.Fatal("local metadata accidentally became serializable", string(wholeProjection))
	}
	if source.Finding.MutationPayload != "PRIVATE_MUTATION" || source.Artifact.FilePath != a.FilePath {
		t.Fatal("local source metadata was substituted")
	}
}

func TestCaptureFindingEvidencePreservesUnavailableAndRejectsUnverifiedProvenance(t *testing.T) {
	for _, scenario := range []string{"missing", "pending", "failed", "legacy", "oversized", "bad_digest", "corrupt_bytes", "foreign_receipt", "foreign_payload", "foreign_campaign", "foreign_run", "old_schema", "missing_matched"} {
		t.Run(scenario, func(t *testing.T) {
			f, p := evidenceSourceFixture(t)
			a := model.Artifact{ID: f.ArtifactID, FindingID: f.ID, State: "READY", FilePath: "source/proof.json"}
			switch scenario {
			case "foreign_payload":
				p.FindingID = uuid.NewString()
			case "foreign_campaign":
				p.CampaignID = uuid.NewString()
			case "foreign_run":
				p.RunID = uuid.NewString()
			case "old_schema":
				p.SchemaVersion = 1
			case "missing_matched":
				p.MatchedExchangeIndex = new(int)
				*p.MatchedExchangeIndex = 8
			}
			raw, _ := json.Marshal(p)
			if scenario == "old_schema" {
				raw = []byte(strings.Replace(string(raw), `"schema_version":2`, `"schema_version":1`, 1))
			}
			a.SHA256, a.SizeBytes = artifactio.Digest(raw), int64(len(raw))
			switch scenario {
			case "pending":
				a.State = "PENDING"
			case "failed":
				a.State = "FAILED"
			case "legacy":
				a.State, a.SHA256 = "", ""
			case "oversized":
				a.SizeBytes = 4<<20 + 1
			case "bad_digest":
				a.SHA256 = strings.Repeat("f", 64)
			case "corrupt_bytes":
				raw = []byte(`{"unverified":"PRIVATE_VALUE"}`)
			case "foreign_receipt":
				a.FindingID = uuid.NewString()
			}
			dir := t.TempDir()
			if err := artifactio.Write(context.Background(), dir, a.FilePath, raw); err != nil {
				t.Fatal(err)
			}
			s := NewEphemeral(Config{ArtifactDir: dir, Findings: evidenceSourceFindingStore{get: func(context.Context, string) (*model.Finding, error) { return &f, nil }}, Artifacts: reportArtifactStoreFunc(func(context.Context, string) (*model.Artifact, error) {
				if scenario == "missing" {
					return nil, nil
				}
				return &a, nil
			})})
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			source, err := s.CaptureFindingEvidence(context.Background(), f.ID, 4<<20)
			if err != nil || source == nil || source.State == "ready" || source.Evidence.State == "ready" {
				t.Fatal("invalid evidence became ready", source, err)
			}
		})
	}
}

func TestCaptureFindingEvidencePropagatesStorageAndCancellation(t *testing.T) {
	f, _ := evidenceSourceFixture(t)
	want := errors.New("private SQL failure")
	s := NewEphemeral(Config{Findings: evidenceSourceFindingStore{get: func(context.Context, string) (*model.Finding, error) { return nil, want }}})
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	if _, err := s.CaptureFindingEvidence(context.Background(), f.ID, 4<<20); !errors.Is(err, want) {
		t.Fatal(err)
	}
	for _, limit := range []int64{0, -1, 4<<20 + 1} {
		if _, err := s.CaptureFindingEvidence(context.Background(), f.ID, limit); PublicError(err).Code != "INVALID_LIMIT" {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	findingStore := evidenceSourceFindingStore{get: func(ctx context.Context, _ string) (*model.Finding, error) { return nil, ctx.Err() }}
	s2 := NewEphemeral(Config{Findings: findingStore})
	t.Cleanup(func() { _ = s2.Close(context.Background()) })
	if _, err := s2.CaptureFindingEvidence(ctx, f.ID, 4<<20); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
