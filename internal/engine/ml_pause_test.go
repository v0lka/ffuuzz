package engine

import (
	"context"
	"errors"
	"testing"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

// Direct engine callers must not bypass the transport-independent admission guard.
func TestPausedMLEngineRejectsBeforeStorageOrWorkerAdmission(t *testing.T) {
	e := NewEngine(nil, nil, nil, nil, "", zerolog.Nop(), WithMLPaused(true))
	c := &model.Campaign{Config: model.CampaignConfig{ML: model.MLConfig{IsolationForest: model.IsolationConfig{Enabled: true}}}}
	if err := e.StartCampaign(context.Background(), c); !errors.Is(err, model.ErrMLPaused) {
		t.Fatal("paused ML reached startup", err)
	}
}

// Previously queued ML reproductions cannot read artifacts or perform HTTP calls.
func TestPausedMLReproductionStopsBeforeArtifactAccess(t *testing.T) {
	status := ""
	findings := &mockReproduceFindingStore{
		getByIDFn: func(context.Context, string) (*model.Finding, error) {
			return &model.Finding{Type: model.FindingIsolationForest}, nil
		},
		setReproduceStatusFn: func(_ context.Context, _ string, value string) error {
			status = value
			return nil
		},
	}
	artifacts := &mockReproduceArtifactStore{getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) {
		t.Fatal("paused ML attempted artifact access")
		return nil, nil
	}}
	w := NewReproduceWorker(findings, artifacts, "", zerolog.Nop())
	w.mlPaused = true
	w.processJob(context.Background(), model.ReproductionAttempt{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", FindingID: "finding", Runs: 3})
	if status != "FAILED" {
		t.Fatal("paused queued work was not terminated", status)
	}
}
