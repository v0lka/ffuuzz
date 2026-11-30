package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/stateful"
	"github.com/rs/zerolog"
)

func explorationSession() model.RecordingSession {
	return model.RecordingSession{ID: "exploration-acceptance", Entries: []model.Exchange{
		{RequestID: "same", Request: model.RequestData{Method: "POST", Path: "/items"}, Response: model.ResponseData{Status: 201, Headers: http.Header{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"id":42}`))}},
		{RequestID: "same", Request: model.RequestData{Method: "GET", Path: "/items/42"}, Response: model.ResponseData{Status: 200}},
		{RequestID: "same", Request: model.RequestData{Method: "DELETE", Path: "/items/42"}, Response: model.ResponseData{Status: 204}},
	}}
}

// Discover read-after-delete through the live frontier and replay its proof with fresh IDs.
func TestStateExplorationHTTPAcceptance(t *testing.T) {
	for _, formal := range []bool{false, true} {
		t.Run(fmt.Sprint("formal=", formal), func(t *testing.T) {
			var fixed atomic.Bool
			var calls, next atomic.Int64
			var mu sync.Mutex
			objects := make(map[string]bool)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.URL.Path == "/health" {
					w.WriteHeader(204)
					return
				}
				if r.Method == "POST" {
					id := fmt.Sprint(next.Add(1) + 1000)
					mu.Lock()
					objects[id] = true
					mu.Unlock()
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(201)
					_, _ = fmt.Fprintf(w, `{"id":%s}`, id)
					return
				}
				id := strings.TrimPrefix(r.URL.Path, "/items/")
				mu.Lock()
				exists := objects[id]
				if r.Method == "DELETE" {
					delete(objects, id)
				}
				mu.Unlock()
				if formal && (exists || fixed.Load()) {
					w.Header().Set("X-Content-Type-Options", "nosniff")
				}
				if !exists {
					if fixed.Load() {
						w.WriteHeader(404)
					} else if !formal {
						w.WriteHeader(500)
					}
					return
				}
				w.WriteHeader(200)
			}))
			defer server.Close()
			session := explorationSession()
			if formal {
				session.Entries = append(session.Entries, model.Exchange{RequestID: "health", Request: model.RequestData{Method: "GET", Path: "/health"}, Response: model.ResponseData{Status: 204}})
			}
			e, _ := stateful.NewExplorer(model.StateMachineLimits{MaxDepth: 3, MaxStates: 64, MaxTransitions: 128}, 1)
			sequence := &mutate.SeqMutator{DependencyInference: true, Explorer: e, MaxExchanges: 3}
			cfg := model.AnomalyConfig{Detect5xx: !formal, DetectHeaderChanges: formal}
			var found *httpAcceptanceRun
			for attempt := 0; attempt < 128 && !e.Finished(); attempt++ {
				before := calls.Load()
				run := runHTTPAcceptance(t, server.URL, session, newCampaignPipeline(model.MutationConfig{Intensity: 1}), sequence, cfg, 1, true, true, true)
				if run.stats.RequestsSent != calls.Load()-before {
					t.Fatal("exploration/control traffic escaped accounting")
				}
				if len(run.findings) > 0 {
					found = run
					break
				}
			}
			if found == nil || len(found.findings) != 1 {
				t.Fatal("bounded frontier missed the known read-after-delete bug", e.Stats())
			}
			finding := found.findings[0]
			if found.status[finding.ID] != model.FindingConfirmed || finding.Reproducibility != 1 || !strings.Contains(finding.MutationType, "seq:state_explore") {
				t.Fatal("exploration finding was not confirmed")
			}
			data, err := os.ReadFile(filepath.Join(found.dir, found.artifacts[finding.ID].FilePath))
			if err != nil {
				t.Fatal(err)
			}
			var artifact model.ArtifactPayload
			if err := json.Unmarshal(data, &artifact); err != nil {
				t.Fatal(err)
			}
			if artifact.SequenceCriterion == nil || artifact.SequenceCriterion.StateTransition == nil || artifact.SequenceCriterion.ControlIndex != 1 || len(artifact.SequenceCriterion.Order) > 3 {
				t.Fatal("saved proof lost its abstract transition")
			}
			// Reduced exploration proofs still compile from successful recorded controls.
			if formal && (!finding.Minimized || artifact.Minimization == nil || artifact.Minimization.OriginalSequenceCriterion == nil || len(artifact.FormalControlSession.Entries) != 3) {
				t.Fatal("exploration minimization lost its original or rebuilt proof")
			}
			if status := httpAcceptanceReproduce(t, found, finding); status != string(model.ReproduceConfirmed) {
				t.Fatal("state transition did not replay", status)
			}
			fixed.Store(true)
			if status := httpAcceptanceReproduce(t, found, finding); status != string(model.ReproduceNotReproduced) {
				t.Fatal("fixed target still confirmed its old transition", status)
			}
		})
	}
}

// An error or a successful response without the promised ID stops before the final action.
func TestStateExplorationPreparationFailureStopsTraffic(t *testing.T) {
	for _, status := range []int{200, 500} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			var calls atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(status)
				_, _ = fmt.Fprint(w, `{}`)
			}))
			defer server.Close()
			e, _ := stateful.NewExplorer(model.StateMachineLimits{}, 1)
			sequence := &mutate.SeqMutator{DependencyInference: true, Explorer: e}
			for attempt := 0; attempt < 2; attempt++ {
				run := runHTTPAcceptance(t, server.URL, explorationSession(), newCampaignPipeline(model.MutationConfig{Intensity: 1}), sequence, model.AnomalyConfig{Detect5xx: true}, 1, true, true)
				if len(run.findings) != 0 || run.stats.RequestsSent != 1 {
					t.Fatalf("failed setup reached the transition or produced a finding: attempt=%d findings=%d stats=%+v", attempt, len(run.findings), run.stats)
				}
			}
			if calls.Load() != 2 || e.Stats().Observed != 0 || e.Stats().Abandoned != 1 {
				t.Fatal("unhealthy state expanded the graph", e.Stats())
			}
		})
	}
}

// A campaign ends on frontier exhaustion, then freezes statistics without retaining its graph.
func TestStateExplorationCampaignWiringAndExhaustion(t *testing.T) {
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls.Add(1); _, _ = fmt.Fprint(w, "ok") }))
	defer server.Close()
	session := model.RecordingSession{ID: "single-action", Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/health"}, Response: model.ResponseData{Status: 200}}}}
	cfg := model.CampaignConfig{Target: model.TargetURL{BaseURL: server.URL}, Limits: model.CampaignLimits{Workers: 4, RPS: 10000, MaxTests: 100, ReqTimeoutMs: 1000}, Mutations: model.MutationConfig{Sequence: true, DependencyInference: true, StateMachine: true, StateMachineLimits: model.StateMachineLimits{MaxDepth: 3}, Intensity: 1}}
	store := &executionCampaignStore{mockCampaignStore: &mockCampaignStore{}}
	engine := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
	engine.runCampaign(context.Background(), "state-explore-campaign", cfg, []model.RecordingSession{session}, nil, nil)
	s := store.snapshot
	if calls.Load() != 2 || !s.StateExploration.Enabled || !s.StateExploration.Exhausted || s.StateExploration.Observed != 1 || s.StateExploration.InFlight != 0 {
		t.Fatalf("bounded campaign did not stop cleanly: calls=%d stats=%+v", calls.Load(), s)
	}
}
