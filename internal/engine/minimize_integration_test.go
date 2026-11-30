package engine

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

func TestControlledMinimizedArtifactReproducesAndAccountsTraffic(t *testing.T) {
	var calls, badState atomic.Int64
	var fixed atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path == "/login" {
			http.SetCookie(w, &http.Cookie{Name: "sid", Value: "fresh", Path: "/"})
			w.Header().Set("X-Token", "fresh-token")
			return
		}
		if r.URL.Path != "/target" {
			return
		}
		cookie, err := r.Cookie("sid")
		if err != nil || cookie.Value != "fresh" || r.URL.Query().Get("token") != "fresh-token" {
			badState.Add(1)
			w.WriteHeader(401)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if !fixed.Load() && r.Header.Get("X-Trigger") == "" && strings.Contains(string(body), `"trigger":true`) {
			w.WriteHeader(500)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	var finding model.Finding
	var artifact model.Artifact
	artifactWrites := 0
	tracker := &executionTracker{}
	rep := replayer.New(nil, zerolog.Nop())
	rep.Traffic = &replayer.TrafficPolicy{Observe: tracker.request}
	w := NewWorker(WorkerConfig{
		CampaignID: "minimize", BaseURL: srv.URL, ArtifactDir: dir,
		Pipeline: mutate.NewPipeline(model.MutationConfig{Headers: true, Header: []string{"remove"}, Intensity: 1}, mutate.PipelineResources{}),
		Detector: anomaly.NewMultiDetector(model.AnomalyConfig{Detect5xx: true}, zerolog.Nop()), AnomalyCfg: model.AnomalyConfig{Detect5xx: true},
		Triager: triage.NewTriager(), Replayer: rep, Campaigns: &mockCampaignStore{}, Logger: zerolog.Nop(), ReqTimeoutMs: 1000,
		TriageCfg:       model.TriageConfig{ConfirmRuns: 3, EnableMinimization: true},
		Findings:        &mockFindingStore{createFn: func(_ context.Context, f model.Finding) error { finding = f; return nil }},
		Artifacts:       &mockArtifactStore{createFn: func(_ context.Context, a model.Artifact) error { artifact = a; artifactWrites++; return nil }},
		ExtractionRules: []replayer.ExtractionRule{{Name: "token", Source: "header", Header: "X-Token", Regex: "(.+)"}},
	})
	session := model.RecordingSession{ID: "seed", Entries: []model.Exchange{
		{RequestID: "login", Request: model.RequestData{Method: "GET", Path: "/login"}},
		{RequestID: "noise", Request: model.RequestData{Method: "GET", Path: "/noise"}},
		{RequestID: "target", Request: model.RequestData{Method: "POST", Path: "/target", Query: "token={{token}}", Headers: http.Header{"X-Trigger": {"normal"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"noise":"xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx","trigger":true}`))}},
		{RequestID: "suffix", Request: model.RequestData{Method: "GET", Path: "/suffix"}},
	}}
	session.Entries[2].Request.Headers["Content-Type"] = []string{"application/json"}
	var seed int64
	for ; seed < 100; seed++ {
		candidate := w.preparer.pipeline.Mutate(session.Entries[2], rand.New(rand.NewSource(seed)), 1)
		if len(candidate.Exchange.Request.Headers["X-Trigger"]) == 0 && len(candidate.Exchange.Request.Headers["Content-Type"]) > 0 {
			break
		}
	}
	if seed == 100 {
		t.Fatal("no mutation seed")
	}
	source := engineSnapshot(t, []model.RecordingSession{session})
	w.source = source
	w.processTask(context.Background(), SeedTask{Session: source.Index()[0], TargetExchange: 2, TargetEndpoint: endpoint.NewKey("POST", "/target"), MutationSeed: seed})
	if source.Stats().CachedBytes != 0 {
		t.Fatal("oversize source lease survived minimization/artifact publication")
	}
	if finding.ID == "" || !finding.Minimized || finding.Details.Minimization == nil || artifactWrites != 1 {
		t.Fatalf("finding=%+v writes=%d calls=%d badState=%d seed=%d", finding, artifactWrites, calls.Load(), badState.Load(), seed)
	}
	data, err := os.ReadFile(filepath.Join(dir, artifact.FilePath))
	if err != nil {
		t.Fatal(err)
	}
	var payload model.ArtifactPayload
	if err := json.Unmarshal(data, &payload); err != nil {
		t.Fatal(err)
	}
	body, _ := base64.StdEncoding.DecodeString(payload.Session.Entries[1].Request.BodyB64)
	if payload.Minimization == nil || !reflect.DeepEqual(payload.Minimization.Info.KeptOriginalIndices, []int{0, 2}) || len(payload.Minimization.OriginalSession.Entries) != 4 || len(payload.OperatorsByExchange) != 2 || len(payload.OperatorsByExchange[1]) == 0 || *payload.MatchedExchangeIndex != 1 || string(body) != `{"trigger":true}` || len(payload.Session.Entries) != 2 || len(payload.ServerErrorControlSession.Entries) != 2 {
		t.Fatalf("incomplete artifact: %+v body=%s", payload, body)
	}
	if payload.Session.Entries[1].Response.Status != 0 || payload.Minimization.Info.ServerErrorEvidence.Verdict != "confirmed" {
		t.Fatal("stale response or missing final proof")
	}
	for _, snapshot := range []struct {
		session model.RecordingSession
		hash    string
	}{{payload.Minimization.OriginalSession, payload.Minimization.Info.OriginalSHA256}, {payload.Session, payload.Minimization.Info.ReducedSHA256}} {
		encoded, err := json.Marshal(snapshot.session)
		if err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256(encoded)
		if hex.EncodeToString(hash[:]) != snapshot.hash {
			t.Fatal("artifact snapshot hash does not match")
		}
	}
	stats := tracker.snapshot()
	if stats.RequestsSent != calls.Load() || stats.RequestsAttempted != calls.Load() || calls.Load() < 50 || badState.Load() != 0 {
		t.Fatalf("wire=%d stats=%+v badState=%d", calls.Load(), stats, badState.Load())
	}
	status := ""
	reproduce := NewReproduceWorker(&mockReproduceFindingStore{getByIDFn: func(context.Context, string) (*model.Finding, error) { return &finding, nil }, setReproduceStatusFn: func(_ context.Context, _ string, s string) error { status = s; return nil }}, &mockReproduceArtifactStore{getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) { return &artifact, nil }}, dir, zerolog.Nop())
	reproduce.processJob(context.Background(), model.ReproductionAttempt{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", FindingID: finding.ID, Runs: 3})
	if status != string(model.ReproduceConfirmed) {
		t.Fatalf("reproduction=%s", status)
	}
	fixed.Store(true)
	reproduce.processJob(context.Background(), model.ReproductionAttempt{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", FindingID: finding.ID, Runs: 3})
	if status != string(model.ReproduceNotReproduced) || badState.Load() != 0 {
		t.Fatalf("fixed reproduction=%s state=%d", status, badState.Load())
	}
}
