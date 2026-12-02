package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

// Manual replay must not report success when its final counters were not saved.
func TestReproduceFinalSnapshotFailureIsVisible(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery == "trigger" {
			w.WriteHeader(500)
		} else {
			w.WriteHeader(200)
		}
	}))
	defer target.Close()
	control := model.RecordingSession{Entries: []model.Exchange{{RequestID: "r", Request: model.RequestData{Method: "GET", Path: "/"}}}}
	candidate := control
	candidate.Entries = append([]model.Exchange(nil), control.Entries...)
	candidate.Entries[0].Request.Query = "trigger"
	index := 0
	payload := model.ArtifactPayload{Target: model.TargetURL{BaseURL: target.URL}, Session: candidate, ServerErrorControlSession: &control,
		MatchedExchangeIndex: &index, FailureCriterion: model.FailureCriterion{Type: model.FindingServerError, HTTPStatus: 500, TimeoutMs: 1000}}
	dir := t.TempDir()
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "finding.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	var statuses []string
	findings := &mockReproduceFindingStore{getByIDFn: func(context.Context, string) (*model.Finding, error) {
		return &model.Finding{ID: "finding", CampaignID: "campaign", Type: model.FindingServerError}, nil
	},
		setReproduceStatusFn: func(_ context.Context, _, status string) error { statuses = append(statuses, status); return nil }}
	artifacts := &mockReproduceArtifactStore{getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) {
		return &model.Artifact{FilePath: "finding.json"}, nil
	}}
	registry := newCampaignTrafficRegistry(registryStore{mockCampaignStore: &mockCampaignStore{}, get: func(context.Context, string) (*model.Campaign, error) { return registryCampaign("campaign"), nil },
		write: func(context.Context, string, model.ExecutionStats) error { return errors.New("stats write failed") }}, zerolog.Nop())
	worker := NewReproduceWorker(findings, artifacts, dir, zerolog.Nop())
	worker.trafficForCampaign = registry.forReproduce
	worker.processJob(context.Background(), model.ReproductionAttempt{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", FindingID: "finding", Runs: 1})
	if len(statuses) != 1 || statuses[0] != string(model.ReproduceFailed) {
		t.Fatal(statuses)
	}
}
