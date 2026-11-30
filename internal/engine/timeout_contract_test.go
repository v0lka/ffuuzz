package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
)

func TestReproduceRejectsUnsafeTimeoutBeforeTraffic(t *testing.T) {
	for _, timeout := range []int64{-1, 120001, math.MaxInt64, math.MaxInt64/int64(time.Millisecond) + 1, (1 << 61) + 1, 1, 120000} {
		t.Run(fmt.Sprint(timeout), func(t *testing.T) {
			var requests atomic.Int32
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			defer target.Close()
			control := model.RecordingSession{Entries: []model.Exchange{{RequestID: "r", Request: model.RequestData{Method: "GET", Path: "/"}}}}
			candidate := model.RecordingSession{Entries: []model.Exchange{{RequestID: "r", Request: model.RequestData{Method: "GET", Path: "/", Query: "trigger"}}}}
			idx := 0
			payload := model.ArtifactPayload{
				Target:  model.TargetURL{BaseURL: target.URL},
				Session: candidate, ServerErrorControlSession: &control, MatchedExchangeIndex: &idx,
				FailureCriterion: model.FailureCriterion{Type: model.FindingServerError, HTTPStatus: 500, TimeoutMs: timeout},
			}
			dir := t.TempDir()
			data, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "finding.json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			var status string
			findings := &mockReproduceFindingStore{
				getByIDFn: func(context.Context, string) (*model.Finding, error) {
					return &model.Finding{ID: "finding", Type: model.FindingServerError}, nil
				},
				setReproduceStatusFn: func(_ context.Context, _, next string) error { status = next; return nil },
			}
			artifacts := &mockReproduceArtifactStore{getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) {
				return &model.Artifact{FilePath: "finding.json"}, nil
			}}
			worker := NewReproduceWorker(findings, artifacts, dir, zerolog.Nop())
			var admissions int
			worker.trafficForCampaign = func(context.Context, string) (*replayer.TrafficPolicy, func() error, error) {
				admissions++
				return nil, func() error { return nil }, nil
			}
			worker.processJob(context.Background(), model.ReproductionAttempt{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", FindingID: "finding", Runs: 1})
			if timeout > 0 && timeout <= 120000 {
				if admissions != 1 || (timeout > 1 && (status != "NOT_REPRODUCED" || requests.Load() == 0)) {
					t.Fatalf("valid timeout no longer replays: status=%s requests=%d admissions=%d", status, requests.Load(), admissions)
				}
			} else if status != "FAILED" || requests.Load() != 0 || admissions != 0 {
				t.Fatalf("unsafe timeout reached replay: status=%s requests=%d admissions=%d", status, requests.Load(), admissions)
			}
		})
	}
}

func TestCampaignDeadlineCancelsActiveReplayAndQueue(t *testing.T) {
	for _, maxTests := range []int{0, 1} {
		t.Run(fmt.Sprint(maxTests), func(t *testing.T) {
			var requests atomic.Int32
			var cancelled atomic.Bool
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				select {
				case <-r.Context().Done():
					cancelled.Store(true)
				case <-time.After(3 * time.Second):
					w.WriteHeader(http.StatusOK)
				}
			}))
			defer target.Close()
			var status model.CampaignStatus
			var findings atomic.Int32
			campaigns := &mockCampaignStore{updateStatusFn: func(_ context.Context, _ string, _, next model.CampaignStatus) (bool, error) {
				status = next
				return true, nil
			}}
			store := &mockFindingStore{createFn: func(context.Context, model.Finding) error { findings.Add(1); return nil }}
			e := NewEngine(campaigns, store, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
			cfg := model.CampaignConfig{
				Target: model.TargetURL{BaseURL: target.URL},
				Limits: model.CampaignLimits{Workers: 1, RPS: 1000, DurationSec: 1, MaxTests: maxTests, ReqTimeoutMs: 5000},
			}
			seeds := []model.RecordingSession{{ID: "seed", Entries: []model.Exchange{{RequestID: "r", Request: model.RequestData{Method: "GET", Path: "/"}}}}}
			started := time.Now()
			e.runCampaign(context.Background(), "deadline", cfg, seeds, nil, nil)
			if elapsed := time.Since(started); elapsed < 900*time.Millisecond || elapsed > 2500*time.Millisecond {
				t.Fatalf("campaign deadline did not bound active work: %v", elapsed)
			}
			// Close waits until the handler observes the disconnected client.
			target.Close()
			if status != model.CampaignFinished || requests.Load() != 1 || !cancelled.Load() || findings.Load() != 0 {
				t.Fatalf("deadline outcome: status=%s requests=%d cancelled=%v findings=%d", status, requests.Load(), cancelled.Load(), findings.Load())
			}
		})
	}
}

// Invalid stored configuration must fail before claiming resources or changing status.
func TestStartCampaignRejectsUnsafeTimingBeforeStateChanges(t *testing.T) {
	for _, limits := range []model.CampaignLimits{
		{ReqTimeoutMs: -1}, {ReqTimeoutMs: 120001}, {ReqTimeoutMs: math.MaxInt64},
		{DurationSec: -1}, {DurationSec: 86401}, {DurationSec: math.MaxInt},
	} {
		t.Run(fmt.Sprint(limits), func(t *testing.T) {
			var transitions int
			campaigns := &mockCampaignStore{updateStatusFn: func(context.Context, string, model.CampaignStatus, model.CampaignStatus) (bool, error) {
				transitions++
				return true, nil
			}}
			e := NewEngine(campaigns, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
			campaign := &model.Campaign{ID: "invalid", Status: model.CampaignCreated, Config: model.CampaignConfig{Limits: limits}}
			if err := e.StartCampaign(context.Background(), campaign); err == nil {
				t.Fatal("invalid timing accepted")
			}
			if transitions != 0 || e.IsRunning(campaign.ID) {
				t.Fatal("timing validation changed campaign state")
			}
		})
	}
}
