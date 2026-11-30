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

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

func TestTimeoutCampaignAndArtifactReplay(t *testing.T) {
	for _, scenario := range []string{"headers", "body", "unstable", "fixed"} {
		t.Run(scenario, func(t *testing.T) {
			var fixed atomic.Bool
			var badState atomic.Int64
			if scenario == "fixed" {
				fixed.Store(true)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/login" {
					http.SetCookie(w, &http.Cookie{Name: "sid", Value: "session", Path: "/"})
					w.Header().Set("X-Token", "fresh-token")
					w.WriteHeader(200)
					return
				}
				cookie, err := r.Cookie("sid")
				if err != nil || cookie.Value != "session" || r.URL.Query().Get("token") != "fresh-token" {
					badState.Add(1)
					w.WriteHeader(401)
					return
				}
				if !fixed.Load() && (r.Header.Get("X-Trigger") == "" || scenario == "unstable") {
					if scenario == "body" {
						_, _ = w.Write([]byte("partial"))
						w.(http.Flusher).Flush()
					}
					<-r.Context().Done()
					return
				}
				_, _ = w.Write([]byte("ok"))
			}))
			defer server.Close()
			dir := t.TempDir()
			var created *model.Finding
			var artifact model.Artifact
			var status model.FindingStatus
			fs := &mockFindingStore{
				createFn:       func(_ context.Context, f model.Finding) error { created = &f; status = f.Status; return nil },
				updateStatusFn: func(_ context.Context, _ string, s model.FindingStatus) error { status = s; return nil },
			}
			worker := NewWorker(WorkerConfig{
				CampaignID: "timeout-test", BaseURL: server.URL, ArtifactDir: dir,
				Pipeline: mutate.NewPipeline(model.MutationConfig{Headers: true, Header: []string{"remove"}, Intensity: 1}, mutate.PipelineResources{}),
				Detector: anomaly.NewMultiDetector(model.AnomalyConfig{Detect5xx: true}, zerolog.Nop()), AnomalyCfg: model.AnomalyConfig{Detect5xx: true},
				Triager: triage.NewTriager(), Replayer: replayer.New(nil, zerolog.Nop()), Findings: fs, Campaigns: &mockCampaignStore{},
				Artifacts:    &mockArtifactStore{createFn: func(_ context.Context, a model.Artifact) error { artifact = a; return nil }},
				ReqTimeoutMs: 100, TriageCfg: model.TriageConfig{ConfirmRuns: 3, EnableMinimization: true}, Logger: zerolog.Nop(),
				ExtractionRules: []replayer.ExtractionRule{{Name: "token", Source: "header", Header: "X-Token", Regex: "(.*)"}},
			})
			session := model.RecordingSession{ID: "seed", Target: model.TargetInfo{Path: "/target"}, Entries: []model.Exchange{
				{RequestID: "prep", Request: model.RequestData{Method: "GET", Path: "/login"}},
				{RequestID: "hit", Request: model.RequestData{Method: "GET", Path: "/target", Query: "token={{token}}", Headers: http.Header{"X-Trigger": {"normal"}}}},
			}}
			worker.processTask(context.Background(), SeedTask{Session: session, TargetExchange: 1, TargetEndpoint: endpoint.NewKey("GET", "/target"), MutationSeed: 7})
			if badState.Load() != 0 {
				t.Fatal("confirmation lost cookies or extraction rules")
			}
			if scenario == "fixed" {
				if created != nil {
					t.Fatalf("fixed target produced finding: %+v", created)
				}
				return
			}
			if created == nil || created.Type != model.FindingTimeout || created.Details.TimeoutEvidence == nil {
				t.Fatalf("timeout not persisted: %+v", created)
			}
			wantStatus := model.FindingConfirmed
			if scenario == "unstable" {
				wantStatus = model.FindingUnconfirmed
			}
			if status != wantStatus || created.Minimized {
				t.Fatalf("status=%v minimized=%v", status, created.Minimized)
			}
			if scenario != "unstable" && created.Reproducibility != 1 {
				t.Fatalf("reproducibility not persisted: %v", created.Reproducibility)
			}
			data, err := os.ReadFile(filepath.Join(dir, artifact.FilePath))
			if err != nil {
				t.Fatal(err)
			}
			var payload model.ArtifactPayload
			if err = json.Unmarshal(data, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.MatchedExchangeIndex == nil || *payload.MatchedExchangeIndex != 1 || payload.TimeoutControlSession == nil || len(payload.TimeoutExtractionRules) != 1 || payload.FailureCriterion.TimeoutMs != 100 || len(payload.FailureCriterion.TimeoutEvidence.Samples) != 9 {
				t.Fatalf("incomplete artifact: %+v", payload)
			}
			if payload.TimeoutControlSession.Entries[1].Request.Headers["X-Trigger"][0] != "normal" || http.Header(payload.Session.Entries[1].Request.Headers).Get("X-Trigger") != "" {
				t.Fatal("control did not restore exactly the triggering mutation")
			}
			phase := replayer.PhaseResponseHeaders
			if scenario == "body" {
				phase = replayer.PhaseResponseBody
			}
			if payload.FailureCriterion.TimeoutPhase != phase {
				t.Fatalf("phase=%s", payload.FailureCriterion.TimeoutPhase)
			}
			var reproduceStatus string
			reproducer := NewReproduceWorker(&mockReproduceFindingStore{
				getByIDFn:            func(_ context.Context, _ string) (*model.Finding, error) { return created, nil },
				setReproduceStatusFn: func(_ context.Context, _ string, s string) error { reproduceStatus = s; return nil },
			}, &mockReproduceArtifactStore{getByFindingIDFn: func(_ context.Context, _ string) (*model.Artifact, error) { return &artifact, nil }}, dir, zerolog.Nop())
			reproducer.processJob(context.Background(), model.ReproductionAttempt{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", FindingID: created.ID, Runs: 3})
			wantReproduce := string(model.ReproduceConfirmed)
			if scenario == "unstable" {
				wantReproduce = string(model.ReproduceInconclusive)
			}
			if reproduceStatus != wantReproduce {
				t.Fatalf("artifact reproduction=%s, want=%s", reproduceStatus, wantReproduce)
			}
			fixed.Store(true)
			reproducer.processJob(context.Background(), model.ReproductionAttempt{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", FindingID: created.ID, Runs: 3})
			if reproduceStatus != string(model.ReproduceNotReproduced) {
				t.Fatalf("fixed target still confirmed: %s", reproduceStatus)
			}
			if badState.Load() != 0 {
				t.Fatal("artifact replay lost session state")
			}
		})
	}
}

func TestUnconfirmedTimeoutDoesNotSuppressLaterConfirmation(t *testing.T) {
	var background atomic.Bool
	background.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if background.Load() || r.Header.Get("X-Trigger") == "" {
			<-r.Context().Done()
			return
		}
		_, _ = w.Write([]byte("healthy"))
	}))
	defer server.Close()
	var findings []model.Finding
	seen := map[string]bool{}
	status := map[string]model.FindingStatus{}
	w := NewWorker(WorkerConfig{
		CampaignID: "timeout-dedup", BaseURL: server.URL, ArtifactDir: t.TempDir(),
		Pipeline: mutate.NewPipeline(model.MutationConfig{Headers: true, Header: []string{"remove"}, Intensity: 1}, mutate.PipelineResources{}),
		Detector: anomaly.NewMultiDetector(model.AnomalyConfig{}, zerolog.Nop()), AnomalyCfg: model.AnomalyConfig{}, Triager: triage.NewTriager(), Replayer: replayer.New(nil, zerolog.Nop()),
		ReqTimeoutMs: 100, TriageCfg: model.TriageConfig{ConfirmRuns: 3}, Campaigns: &mockCampaignStore{}, Artifacts: &mockArtifactStore{}, Logger: zerolog.Nop(),
		Findings: &mockFindingStore{existsBySignatureFn: func(_ context.Context, _ string, sig string) (bool, error) { return seen[sig], nil }, createFn: func(_ context.Context, f model.Finding) error {
			findings = append(findings, f)
			seen[f.Signature] = true
			status[f.ID] = f.Status
			return nil
		}, updateStatusFn: func(_ context.Context, id string, s model.FindingStatus) error { status[id] = s; return nil }},
	})
	session := model.RecordingSession{ID: "seed", Entries: []model.Exchange{{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/target", Headers: http.Header{"X-Trigger": {"normal"}}}}}}
	task := SeedTask{Session: session, TargetExchange: 0, TargetEndpoint: endpoint.NewKey("GET", "/target"), MutationSeed: 7}
	w.processTask(context.Background(), task)
	background.Store(false)
	w.processTask(context.Background(), task)
	w.processTask(context.Background(), task)
	if len(findings) != 2 || status[findings[0].ID] != model.FindingUnconfirmed || status[findings[1].ID] != model.FindingConfirmed || findings[0].Signature == findings[1].Signature {
		t.Fatalf("findings=%+v statuses=%v", findings, status)
	}
}
