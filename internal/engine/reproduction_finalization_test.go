package engine

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

// A terminal replay receipt becomes visible only after its explicit traffic flush.
func TestReplayNeverPublishesTerminalBeforeFlush(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.RawQuery == "trigger" {
			w.WriteHeader(500)
		} else {
			w.WriteHeader(200)
		}
	}))
	defer target.Close()
	control := model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/"}}}}
	candidate := control
	candidate.Entries = append([]model.Exchange(nil), control.Entries...)
	candidate.Entries[0].Request.Query = "trigger"
	index := 0
	payload := model.ArtifactPayload{Target: model.TargetURL{BaseURL: target.URL}, Session: candidate, ServerErrorControlSession: &control, MatchedExchangeIndex: &index, FailureCriterion: model.FailureCriterion{Type: model.FindingServerError, HTTPStatus: 500, TimeoutMs: 1000}}
	dir := t.TempDir()
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "evidence.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	var terminal atomic.Int32
	f := &mockReproduceFindingStore{getByIDFn: func(context.Context, string) (*model.Finding, error) {
		return &model.Finding{ID: "finding", CampaignID: "campaign", Type: model.FindingServerError}, nil
	}, setReproduceStatusFn: func(context.Context, string, string) error { terminal.Add(1); return nil }}
	a := &mockReproduceArtifactStore{getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) {
		return &model.Artifact{FilePath: "evidence.json"}, nil
	}}
	entered, unblock, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	w := NewReproduceWorker(f, a, dir, zerolog.Nop())
	w.trafficForCampaign = func(context.Context, string) (*replayer.TrafficPolicy, func() error, error) {
		return &replayer.TrafficPolicy{}, func() error { close(entered); <-unblock; return nil }, nil
	}
	go func() {
		defer close(done)
		w.processJob(context.Background(), model.ReproductionAttempt{ID: "attempt", FindingID: "finding", Runs: 1})
	}()
	<-entered
	if terminal.Load() != 0 {
		close(unblock)
		<-done
		t.Fatal("terminal result published while flush is blocked")
	}
	close(unblock)
	<-done
	if terminal.Load() != 1 {
		t.Fatal("expected one terminal commit", terminal.Load())
	}
}

func TestUnusableControlsRemainInconclusive(t *testing.T) {
	for _, verdict := range []string{"unstable_control", "baseline_server_error", "comparison_limit", "incomplete"} {
		if got := reproductionStatus(false, verdict); got != model.ReproduceInconclusive {
			t.Fatal(verdict, got)
		}
	}
	if reproductionStatus(false, "not_reproduced") != model.ReproduceNotReproduced || reproductionStatus(true, "confirmed") != model.ReproduceConfirmed {
		t.Fatal("conclusive verdict lost")
	}
}

// Failed controls never become healthy merely because their samples were collected.
func TestReproductionCountsHealthyControlObservations(t *testing.T) {
	evidence := &model.FormalEvidence{Runs: 1, ControlSamples: 2, Samples: []model.FormalSample{
		{Run: 1, Role: "control_before", Outcome: "response", HTTPStatus: 500},
		{Run: 1, Role: "control_after", Outcome: "response", HTTPStatus: 200},
	}}
	if got := reproductionEvidence(evidence); got.HealthyControls != 1 {
		t.Fatal(got.HealthyControls)
	}
}
