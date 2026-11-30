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
	"github.com/rs/zerolog"
)

// Sequence-only probes use real fresh objects, original controls, and durable replay plans.
func TestSemanticSequenceHTTPAcceptance(t *testing.T) {
	for _, op := range []string{"drop_setup", "consumer_before_producer", "cleanup_without_creation", "replay_cleanup"} {
		t.Run(op, func(t *testing.T) {
			var fixed atomic.Bool
			var calls, next, invalid atomic.Int64
			var mu sync.Mutex
			resources := make(map[string]bool)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if r.Header.Get("X-Unrelated") != "preserved" {
					t.Error("sequence probe changed a request header")
				}
				if r.URL.Path == "/health" {
					w.WriteHeader(204)
					return
				}
				if r.Method == "POST" && r.URL.Path == "/users" {
					id := fmt.Sprint(next.Add(1) + 1000)
					mu.Lock()
					resources[id] = true
					mu.Unlock()
					w.WriteHeader(201)
					_, _ = fmt.Fprintf(w, `{"id":%s}`, id)
					return
				}
				id := strings.TrimPrefix(r.URL.Path, "/users/")
				mu.Lock()
				valid := resources[id]
				if r.Method == "DELETE" && valid {
					resources[id] = false
				}
				mu.Unlock()
				if !valid {
					invalid.Add(1)
					if fixed.Load() {
						w.WriteHeader(404)
					} else {
						w.WriteHeader(500)
					}
					_, _ = fmt.Fprint(w, `{"error":"unknown resource"}`)
					return
				}
				w.WriteHeader(204)
			}))
			defer server.Close()
			method := "GET"
			if op == "cleanup_without_creation" || op == "replay_cleanup" {
				method = "DELETE"
			}
			session := model.RecordingSession{ID: "semantic-" + op, Entries: []model.Exchange{
				{RequestID: "repeated-id", Request: model.RequestData{Method: "POST", Path: "/users", Headers: http.Header{"X-Unrelated": {"preserved"}}}, Response: model.ResponseData{Status: 201, Headers: http.Header{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"id":42}`))}},
				{RequestID: "repeated-id", Request: model.RequestData{Method: method, Path: "/users/42", Headers: http.Header{"X-Unrelated": {"preserved"}}}, Response: model.ResponseData{Status: 204}},
			}}
			// An unrelated middle step exercises proof rebuilding and persisted reproduction.
			if op == "replay_cleanup" {
				health := model.Exchange{RequestID: "health", Request: model.RequestData{Method: "GET", Path: "/health", Headers: http.Header{"X-Unrelated": {"preserved"}}}, Response: model.ResponseData{Status: 204}}
				session.Entries = append(session.Entries[:1], append([]model.Exchange{health}, session.Entries[1:]...)...)
			}
			// A configured header mutator would erase evidence unless semantic requests stay intact.
			pipeline := newCampaignPipeline(model.MutationConfig{Headers: true, Header: []string{"remove"}, Intensity: 1})
			sequence := &mutate.SeqMutator{EnabledOps: []string{op}, DependencyInference: true, MaxExchanges: 8}
			before := calls.Load()
			run := runHTTPAcceptance(t, server.URL, session, pipeline, sequence, model.AnomalyConfig{Detect5xx: true}, 1, true, true, true)
			if len(run.findings) != 1 || run.status[run.findings[0].ID] != model.FindingConfirmed || run.findings[0].Reproducibility != 1 {
				t.Fatalf("sequence bug not confirmed: findings=%d statuses=%v", len(run.findings), run.status)
			}
			if run.stats.RequestsSent != calls.Load()-before || run.stats.MutationsApplied != 1 {
				t.Fatalf("sequence/control counters disagree: %+v calls=%d", run.stats, calls.Load()-before)
			}
			finding := run.findings[0]
			artifact := run.artifacts[finding.ID]
			data, err := os.ReadFile(filepath.Join(run.dir, artifact.FilePath))
			if err != nil {
				t.Fatal(err)
			}
			var payload model.ArtifactPayload
			if err := json.Unmarshal(data, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.SequenceCriterion == nil || payload.SequenceCriterion.Operator != op || payload.SequenceCriterion.ControlIndex != 1 || payload.ServerErrorControlSession == nil || len(payload.ServerErrorControlSession.Entries) != 2 || payload.MutationTrace == nil || len(payload.MutationTrace.SequenceChanges) != 1 {
				t.Fatal("artifact lost its sequence proof")
			}
			if payload.Session.EntryCount != len(payload.Session.Entries) {
				t.Fatal("artifact step count differs from its saved sequence")
			}
			minimized := op == "replay_cleanup"
			verdict := "unchanged"
			if minimized {
				verdict = "minimized"
			}
			if finding.Minimized != minimized || finding.Details.Minimization == nil || finding.Details.Minimization.Verdict != verdict {
				t.Fatal("sequence minimization outcome differs from saved proof")
			}
			if minimized && (payload.Minimization == nil || payload.Minimization.OriginalSequenceCriterion == nil || payload.Minimization.OriginalSequenceCriterion.Consumer != 2) {
				t.Fatal("original sequence criterion was not retained")
			}
			for _, changes := range payload.MutationTrace.ChangesByExchange {
				if len(changes) != 0 {
					t.Fatal("unrelated wire mutation contaminated sequence proof")
				}
			}
			if status := httpAcceptanceReproduce(t, run, finding); status != string(model.ReproduceConfirmed) {
				t.Fatal("saved sequence did not reproduce", status)
			}
			fixed.Store(true)
			if status := httpAcceptanceReproduce(t, run, finding); status != string(model.ReproduceNotReproduced) {
				t.Fatal("fixed target retained a sequence finding", status)
			}
			beforeInvalid := invalid.Load()
			clean := runHTTPAcceptance(t, server.URL, session, pipeline, sequence, model.AnomalyConfig{Detect5xx: true}, 1, true, true)
			if len(clean.findings) != 0 || invalid.Load() <= beforeInvalid {
				t.Fatal("corrected target was not actually probed cleanly")
			}
		})
	}
}

func TestSemanticSequenceCampaignWiring(t *testing.T) {
	var creates, deletes atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "POST" {
			creates.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"id":1001}`)
		} else {
			deletes.Add(1)
			w.WriteHeader(204)
		}
	}))
	defer server.Close()
	session := model.RecordingSession{ID: "semantic-campaign", Entries: []model.Exchange{
		{Request: model.RequestData{Method: "POST", Path: "/users"}, Response: model.ResponseData{Status: 201, Headers: http.Header{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"id":42}`))}},
		{Request: model.RequestData{Method: "DELETE", Path: "/users/42"}},
	}}
	cfg := model.CampaignConfig{Target: model.TargetURL{BaseURL: server.URL}, Limits: model.CampaignLimits{Workers: 1, RPS: 100, MaxTests: 1, ReqTimeoutMs: 1000}, Mutations: model.MutationConfig{Sequence: true, DependencyInference: true, Seq: []string{"replay_cleanup"}, Intensity: 1}}
	engine := NewEngine(&mockCampaignStore{}, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
	engine.runCampaign(context.Background(), "semantic-campaign", cfg, []model.RecordingSession{session}, nil, nil)
	if creates.Load() != 1 || deletes.Load() != 2 || session.Entries[1].ReplayState != nil {
		t.Fatal("campaign flags did not reach the semantic generator")
	}
}

// Formal baselines restore the original DELETE, not the candidate's extra occurrence.
func TestSemanticSequenceFormalHTTPAcceptance(t *testing.T) {
	var fixed atomic.Bool
	var next, calls atomic.Int64
	var mu sync.Mutex
	resources := make(map[string]bool)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method == "POST" {
			id := fmt.Sprint(next.Add(1) + 1000)
			mu.Lock()
			resources[id] = true
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":%s}`, id)
			return
		}
		mu.Lock()
		id := strings.TrimPrefix(r.URL.Path, "/users/")
		exists := resources[id]
		delete(resources, id)
		mu.Unlock()
		// The planted bug drops a security header only on repeated cleanup.
		if exists || fixed.Load() {
			w.Header().Set("X-Content-Type-Options", "nosniff")
		}
		w.WriteHeader(204)
	}))
	defer server.Close()
	session := model.RecordingSession{ID: "semantic-formal", Entries: []model.Exchange{
		{RequestID: "same", Request: model.RequestData{Method: "POST", Path: "/users"}, Response: model.ResponseData{Status: 201, Headers: http.Header{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"id":42}`))}},
		{RequestID: "same", Request: model.RequestData{Method: "DELETE", Path: "/users/42"}, Response: model.ResponseData{Status: 204}},
	}}
	sequence := &mutate.SeqMutator{EnabledOps: []string{"replay_cleanup"}, DependencyInference: true, MaxExchanges: 8}
	cfg := model.AnomalyConfig{DetectHeaderChanges: true}
	before := calls.Load()
	run := runHTTPAcceptance(t, server.URL, session, newCampaignPipeline(model.MutationConfig{Intensity: 1}), sequence, cfg, 1, true, true, true)
	if len(run.findings) != 1 {
		t.Fatalf("formal sequence probe produced %d findings", len(run.findings))
	}
	finding := run.findings[0]
	if finding.Type != model.FindingHeaderChange || run.status[finding.ID] != model.FindingConfirmed || finding.Details.FormalEvidence == nil || finding.Details.FormalEvidence.Verdict != "confirmed" || run.stats.RequestsSent != calls.Load()-before {
		t.Fatal("live formal controls lost the original sequence target")
	}
	if status := httpAcceptanceReproduce(t, run, finding); status != string(model.ReproduceConfirmed) {
		t.Fatal("saved formal sequence did not reproduce", status)
	}
	fixed.Store(true)
	if status := httpAcceptanceReproduce(t, run, finding); status != string(model.ReproduceNotReproduced) {
		t.Fatal("fixed header still confirms old formal evidence", status)
	}
	clean := runHTTPAcceptance(t, server.URL, session, newCampaignPipeline(model.MutationConfig{Intensity: 1}), sequence, cfg, 1, true, true)
	if len(clean.findings) != 0 {
		t.Fatal("corrected sequence target retained a formal finding")
	}
}
