package engine

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

type rejectedRunInputs struct{ inputs *model.CampaignRunInputs }

func (s rejectedRunInputs) SaveRunInputs(context.Context, string, string, json.RawMessage, func(func(model.RecordingSession) error) error) error {
	return model.ErrStorageLimit
}
func (s rejectedRunInputs) ReadRunInputs(context.Context, string, string, model.StorageLimits, func(model.RecordingSession) error) (*model.CampaignRunInputs, error) {
	return s.inputs, nil
}

// A failed archive never degrades into an unretained run or sends target traffic.
func TestRunInputSaveFailurePreventsTrafficAndReleasesStartup(t *testing.T) {
	var sent atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { sent.Add(1) }))
	defer target.Close()
	c := model.Campaign{ID: "retention", Status: model.CampaignCreated, RecordingIDs: []string{"seed"}, Config: model.CampaignConfig{Reproducibility: model.RunInputRetention{RetainInputs: true}, Target: model.TargetURL{BaseURL: target.URL}, Limits: model.CampaignLimits{Workers: 1, RPS: 1000, MaxTests: 1, ReqTimeoutMs: 1000}}}
	store := &runHistoryFixture{mockCampaignStore: &mockCampaignStore{}, campaign: c}
	e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, corpus.NewManager(resourceRecordings{}, zerolog.Nop()), t.TempDir(), zerolog.Nop(), WithRunInputs(rejectedRunInputs{}, model.DefaultStorageLimits()))
	defer func() { _ = e.StopAll(context.Background()) }()
	if err := e.StartCampaign(context.Background(), &c); !errors.Is(err, model.ErrStorageLimit) {
		t.Fatal(err)
	}
	if sent.Load() != 0 || e.IsRunning(c.ID) || e.resources.workers != 0 || len(store.history) != 1 || store.history[0].Status != model.CampaignFailed {
		t.Fatal("failed retention allowed execution or leaked admission", sent.Load(), store.history)
	}
}

// An unsupported historical algorithm cannot silently fall back to fresh inputs.
func TestRepeatRejectsIncompatibleVersionBeforeAdmission(t *testing.T) {
	inputs := &model.CampaignRunInputs{Version: model.CampaignRunInputVersion, Run: model.CampaignRun{ConfigVersion: model.CampaignRunConfigVersion, AlgorithmVersion: "future-scheduler"}}
	e := NewEngine(nil, nil, nil, nil, "", zerolog.Nop(), WithRunInputs(rejectedRunInputs{inputs: inputs}, model.DefaultStorageLimits()))
	if err := e.RepeatCampaignRun(context.Background(), &model.Campaign{ID: "test"}, "run"); !errors.Is(err, model.ErrIncompatibleRun) {
		t.Fatal(err)
	}
	if len(e.running) != 0 || e.resources.workers != 0 {
		t.Fatal("incompatible run consumed execution capacity")
	}
}
