package engine

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"github.com/rs/zerolog"
)

// Use real rotating IDs/tokens through generation, controlled proof and saved replay.
func TestStatefulCampaignAcceptance(t *testing.T) {
	var next, calls, consumed, stale atomic.Int64
	var fixed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.Method == "POST" && r.URL.Path == "/users" {
			id := next.Add(1) + 1000
			w.WriteHeader(201)
			_, _ = fmt.Fprintf(w, `{"id":%d,"access_token":"fresh-token-%d"}`, id, id)
			return
		}
		id := strings.TrimPrefix(r.URL.Path, "/users/")
		n, err := strconv.ParseInt(id, 10, 64)
		if err != nil || n <= 1000 || r.Header.Get("Authorization") != "Bearer fresh-token-"+id {
			stale.Add(1)
			w.WriteHeader(401)
			return
		}
		consumed.Add(1)
		if r.Header.Get("X-Probe") == "error" {
			if fixed.Load() {
				w.WriteHeader(400)
			} else {
				w.WriteHeader(500)
			}
			_, _ = fmt.Fprint(w, `{"error":"invalid probe"}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"ok":true}`)
	}))
	defer server.Close()
	session := model.RecordingSession{ID: "rotating-ids", Entries: []model.Exchange{
		{RequestID: "create", Request: model.RequestData{Method: "POST", Path: "/users"}, Response: model.ResponseData{Status: 201, Headers: http.Header{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"id":42,"access_token":"recorded-token"}`))}},
		{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/users/42", Headers: http.Header{"Authorization": {"Bearer recorded-token"}, "X-Probe": {"safe"}}}, Response: model.ResponseData{Status: 200}},
	}}
	original, _ := json.Marshal(session)
	pipeline := newCampaignPipeline(model.MutationConfig{
		Headers: true, Header: []string{"dict_substitute"}, Intensity: 1,
		HeaderDictionary: map[string][]string{"X-Probe": {"error"}},
	})
	var seed int64
	for ; seed < 128; seed++ {
		candidate := pipeline.Mutate(model.CloneExchange(session.Entries[1]), rand.New(rand.NewSource(seed)), 1)
		if candidate.Status == mutate.MutationApplied && candidate.Exchange.Request.Headers["X-Probe"][0] == "error" && reflect.DeepEqual(candidate.Exchange.Request.Headers["Authorization"], session.Entries[1].Request.Headers["Authorization"]) {
			break
		}
	}
	if seed == 128 {
		t.Fatal("fixture mutation did not generate a probe")
	}
	beforeCalls := calls.Load()
	run := runHTTPAcceptance(t, server.URL, session, pipeline, nil, model.AnomalyConfig{Detect5xx: true}, seed, false, true)
	if len(run.findings) != 1 || run.findings[0].Type != model.FindingServerError || run.status[run.findings[0].ID] != model.FindingConfirmed || stale.Load() != 0 || consumed.Load() < 4 {
		t.Fatalf("fresh state did not survive confirmation: findings=%d stale=%d consumed=%d", len(run.findings), stale.Load(), consumed.Load())
	}
	if run.stats.RequestsSent != calls.Load()-beforeCalls || run.stats.MutationsApplied != 1 {
		t.Fatal("state preparation or controls bypassed campaign accounting")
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
	if len(payload.Session.Entries) != 2 || payload.Session.Entries[1].Request.Path != "/users/42" || payload.Session.Entries[1].ReplayState == nil || len(payload.Session.Entries[1].ReplayState.Bindings) != 2 || payload.ServerErrorControlSession == nil || len(payload.ServerErrorControlSession.Entries[1].ReplayState.Bindings) != 2 {
		t.Fatal("saved proof lost its original logical bindings")
	}
	if status := httpAcceptanceReproduce(t, run, finding); status != string(model.ReproduceConfirmed) {
		t.Fatal("artifact did not rebuild fresh state:", status)
	}
	fixed.Store(true)
	if status := httpAcceptanceReproduce(t, run, finding); status != string(model.ReproduceNotReproduced) {
		t.Fatal("corrected application still reproduced:", status)
	}
	clean := runHTTPAcceptance(t, server.URL, session, pipeline, nil, model.AnomalyConfig{Detect5xx: true}, seed, false, true)
	if len(clean.findings) != 0 || stale.Load() != 0 {
		t.Fatal("fresh state generated a finding on the corrected target")
	}
	after, _ := json.Marshal(session)
	if string(after) != string(original) {
		t.Fatal("campaign preparation modified the borrowed corpus seed")
	}
}

// The persisted campaign switch must reach every worker, including concurrent tasks.
func TestStatefulCampaignConfigWiring(t *testing.T) {
	var calls, used, stale atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := calls.Add(1) + 1000
		if r.Method == "POST" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprintf(w, `{"id":%d}`, n)
			return
		}
		if r.URL.Path == "/users/42" {
			stale.Add(1)
		}
		used.Add(1)
		w.WriteHeader(204)
	}))
	defer server.Close()
	session := model.RecordingSession{ID: "config-wiring", Entries: []model.Exchange{
		{RequestID: "setup", Request: model.RequestData{Method: "POST", Path: "/users"}, Response: model.ResponseData{Status: 201, Headers: http.Header{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"id":42}`))}},
		{RequestID: "use", Request: model.RequestData{Method: "GET", Path: "/users/42"}},
	}}
	cfg := model.CampaignConfig{Target: model.TargetURL{BaseURL: server.URL}, Limits: model.CampaignLimits{Workers: 4, RPS: 200, MaxTests: 8, ReqTimeoutMs: 1000}, Mutations: model.MutationConfig{DependencyInference: true}}
	engine := NewEngine(&mockCampaignStore{}, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
	engine.runCampaign(context.Background(), "stateful-config", cfg, []model.RecordingSession{session}, nil, nil)
	if calls.Load() != 16 || used.Load() != 8 || stale.Load() != 0 || session.Entries[1].ReplayState != nil || session.Entries[1].Request.Path != "/users/42" {
		t.Fatalf("campaign switch was lost or shared source changed: calls=%d used=%d stale=%d", calls.Load(), used.Load(), stale.Load())
	}
}
