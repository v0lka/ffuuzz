package engine

import (
	"context"
	"encoding/json"
	"errors"
	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
	"strings"
	"testing"
)

type uncertainFindingStore struct {
	mockFindingStore
	saved          *model.Finding
	offline        bool
	inserts, reads int
}

func (s *uncertainFindingStore) CreateWithArtifact(_ context.Context, f model.Finding, _ model.Artifact) error {
	s.inserts++
	if s.saved == nil {
		copy := f
		s.saved = &copy
	}
	return errors.New("commit acknowledgement lost")
}
func (s *uncertainFindingStore) GetByID(_ context.Context, id string) (*model.Finding, error) {
	s.reads++
	if s.offline {
		return nil, errors.New("database unavailable")
	}
	if s.saved != nil && s.saved.ID == id {
		return s.saved, nil
	}
	return nil, nil
}

func TestInitialFindingCommitReconcilesExactEvidenceWithoutReplay(t *testing.T) {
	for _, outage := range []bool{false, true} {
		t.Run(map[bool]string{false: "lost_ack", true: "outage"}[outage], func(t *testing.T) {
			store := &uncertainFindingStore{offline: outage}
			q := newCompletionQueue()
			writes, receipts, counters := 0, 0, 0
			var encoded []byte
			worker := NewWorker(WorkerConfig{CampaignID: "campaign", Findings: store, Campaigns: &mockCampaignStore{incrementTestsFn: func(context.Context, string, int) error { counters++; return nil }}, Triager: triage.NewTriager(), Artifacts: &mockArtifactStore{publicationFn: func(_ context.Context, a model.Artifact) error {
				receipts++
				if a.State != "READY" {
					t.Error(a.State)
				}
				return nil
			}}, ArtifactWriter: func(_ context.Context, _ string, data []byte) error {
				writes++
				encoded = append([]byte(nil), data...)
				return nil
			}, completions: q, Logger: zerolog.Nop()})
			if outage {
				p := newArtifactPipeline(model.DefaultArtifactPipelineConfig(), worker.evidenceForTest().publisher.publishArtifact, nil, nil)
				worker.evidenceForTest().publication = p
				defer p.CloseAndWait()
			}
			session := model.RecordingSession{ID: "seed", Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/original"}}}}
			err := worker.processorForTest().handleHit(context.Background(), anomaly.AnomalyHit{Type: model.FindingRegexMatch, Method: "GET", Endpoint: "/original"}, session, nil, "/original", 42, nil)
			if outage {
				if err == nil || writes != 0 || q.bytes == 0 {
					t.Fatal("uncertain evidence was dropped", err, writes, q.bytes)
				}
				session.Entries[0].Request.Path = "/changed"
				worker.evidenceForTest().publication.CloseAndWait()
				store.offline = false
				if err = q.Flush(context.Background()); err != nil {
					t.Fatal(err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			var payload model.ArtifactPayload
			if err := json.Unmarshal(encoded, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Session.Entries[0].Request.Path != "/original" || payload.MutationSeed != 42 || strings.Contains(string(encoded), "/changed") {
				t.Fatal(string(encoded))
			}
			if store.inserts != 1 || writes != 1 || receipts != 1 || counters != 0 || q.ordinary != 0 || q.bytes != 0 || len(q.pending) != 0 {
				t.Fatal(store.inserts, writes, receipts, counters, q.ordinary, q.bytes)
			}
		})
	}
}
