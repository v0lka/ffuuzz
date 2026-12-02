package engine

import (
	"context"
	"encoding/json"
	"fmt"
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

func TestServerErrorCampaignAndControlledArtifact(t *testing.T) {
	for _, kind := range []string{"fresh", "dynamic", "baseline5xx", "unstable", "fixed", "later-confirmed"} {
		t.Run(kind, func(t *testing.T) {
			var fixed, background atomic.Bool
			var badState, targetCalls atomic.Int64
			fixed.Store(kind == "fixed")
			background.Store(kind == "baseline5xx" || kind == "later-confirmed")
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
				n := targetCalls.Add(1)
				status := 200
				if !fixed.Load() && (background.Load() || r.Header.Get("X-Trigger") == "") {
					status = 500
				}
				if kind == "dynamic" && status == 200 && n%2 == 0 {
					status = 201
				}
				if kind == "unstable" && n == 10 {
					status = 503
				}
				w.WriteHeader(status)
				_, _ = fmt.Fprintf(w, "response-id=%d status=%d", n, status)
			}))
			defer server.Close()
			dir := t.TempDir()
			var findings []model.Finding
			var artifact model.Artifact
			seen := map[string]bool{}
			statuses := map[string]model.FindingStatus{}
			worker := NewWorker(WorkerConfig{
				CampaignID: "server-error-test", BaseURL: server.URL, ArtifactDir: dir,
				Pipeline: mutate.NewPipeline(model.MutationConfig{Headers: true, Header: []string{"remove"}, Intensity: 1}, mutate.PipelineResources{}),
				Detector: anomaly.NewMultiDetector(model.AnomalyConfig{Detect5xx: true}, zerolog.Nop()), AnomalyCfg: model.AnomalyConfig{Detect5xx: true},
				Triager: triage.NewTriager(), Replayer: replayer.New(nil, zerolog.Nop()), Campaigns: &mockCampaignStore{}, Logger: zerolog.Nop(),
				ReqTimeoutMs: 1000, TriageCfg: model.TriageConfig{ConfirmRuns: 3, EnableMinimization: true},
				Findings: &mockFindingStore{existsBySignatureFn: func(_ context.Context, _ string, sig string) (bool, error) { return seen[sig], nil },
					createFn: func(_ context.Context, f model.Finding) error {
						findings = append(findings, f)
						seen[f.Signature] = true
						statuses[f.ID] = f.Status
						return nil
					},
					updateStatusFn: func(_ context.Context, id string, status model.FindingStatus) error {
						statuses[id] = status
						return nil
					}},
				Artifacts:        &mockArtifactStore{createFn: func(_ context.Context, a model.Artifact) error { artifact = a; return nil }},
				ExtractionRules:  []replayer.ExtractionRule{{Name: "token", Source: "header", Header: "X-Token", Regex: "(.*)"}},
				RecordedStatuses: map[string]int{endpoint.NewKey("GET", "/target").String(): 502},
			})
			session := model.RecordingSession{ID: "seed", Target: model.TargetInfo{Path: "/incorrect-recording-root"}, Entries: []model.Exchange{
				{RequestID: "prep", Request: model.RequestData{Method: "GET", Path: "/login"}},
				{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/target", Query: "token={{token}}", Headers: http.Header{"X-Trigger": {"normal"}}}},
			}}
			task := SeedTask{Session: session, TargetExchange: 1, TargetEndpoint: endpoint.NewKey("GET", "/target"), MutationSeed: 7}
			worker.processTask(context.Background(), task)
			if kind == "fixed" {
				if len(findings) != 0 {
					t.Fatal("fixed target produced 5xx finding")
				}
				return
			}
			if len(findings) != 1 || findings[0].Details.BaselineStatus != 502 {
				t.Fatalf("recorded baseline suppressed a candidate or was keyed to the wrong exchange: %+v", findings)
			}
			if kind == "later-confirmed" {
				background.Store(false)
				worker.processTask(context.Background(), task)
				if len(findings) != 2 || statuses[findings[1].ID] != model.FindingConfirmed || findings[0].Signature == findings[1].Signature {
					t.Fatal("unconfirmed background error blocked later confirmation")
				}
			}
			f := findings[len(findings)-1]
			evidence := f.Details.ServerErrorEvidence
			wantConfirmed := kind == "fresh" || kind == "dynamic" || kind == "later-confirmed"
			if evidence == nil || (statuses[f.ID] == model.FindingConfirmed) != wantConfirmed || len(evidence.Samples) != 9 || f.Minimized {
				t.Fatalf("finding=%+v evidence=%+v", f, evidence)
			}
			if wantConfirmed && f.Reproducibility != 1 {
				t.Fatal("reproducibility was not persisted")
			}
			if kind == "baseline5xx" && evidence.Verdict != "baseline_server_error" {
				t.Fatalf("verdict=%s", evidence.Verdict)
			}
			data, err := os.ReadFile(filepath.Join(dir, artifact.FilePath))
			if err != nil {
				t.Fatal(err)
			}
			var payload model.ArtifactPayload
			if err = json.Unmarshal(data, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.ServerErrorControlSession == nil || payload.TimeoutControlSession != nil || len(payload.ServerErrorExtractionRules) != 1 || payload.MatchedExchangeIndex == nil || *payload.MatchedExchangeIndex != 1 || payload.FailureCriterion.HTTPStatus != 500 || payload.FailureCriterion.ServerErrorEvidence == nil {
				t.Fatalf("incomplete 5xx artifact: %+v", payload)
			}
			var reproduceStatus string
			reproducer := NewReproduceWorker(&mockReproduceFindingStore{getByIDFn: func(context.Context, string) (*model.Finding, error) { return &f, nil }, setReproduceStatusFn: func(_ context.Context, _ string, status string) error { reproduceStatus = status; return nil }},
				&mockReproduceArtifactStore{getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) { return &artifact, nil }}, dir, zerolog.Nop())
			// The unstable target recovers after its single failed control.
			reproducer.processJob(context.Background(), model.ReproductionAttempt{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", FindingID: f.ID, Runs: 3})
			wantReproduce := string(model.ReproduceConfirmed)
			if kind == "baseline5xx" {
				wantReproduce = string(model.ReproduceInconclusive)
			}
			if reproduceStatus != wantReproduce {
				t.Fatalf("reproduction=%s want=%s", reproduceStatus, wantReproduce)
			}
			fixed.Store(true)
			reproducer.processJob(context.Background(), model.ReproductionAttempt{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", FindingID: f.ID, Runs: 3})
			if reproduceStatus != string(model.ReproduceNotReproduced) {
				t.Fatal("fixed target still confirms 5xx")
			}
			if badState.Load() != 0 {
				t.Fatal("controlled replay lost cookies or variables")
			}
		})
	}
}

func TestServerErrorLegacyArtifactRequiresControl(t *testing.T) {
	dir := t.TempDir()
	payload := model.ArtifactPayload{
		Target:  model.TargetURL{BaseURL: "http://127.0.0.1:1"},
		Session: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/"}}}},
	}
	data, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "legacy.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	status := ""
	w := NewReproduceWorker(&mockReproduceFindingStore{getByIDFn: func(context.Context, string) (*model.Finding, error) {
		return &model.Finding{ID: "old", Type: model.FindingServerError}, nil
	}, setReproduceStatusFn: func(_ context.Context, _ string, s string) error { status = s; return nil }},
		&mockReproduceArtifactStore{getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) {
			return &model.Artifact{FilePath: "legacy.json"}, nil
		}}, dir, zerolog.Nop())
	w.processJob(context.Background(), model.ReproductionAttempt{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", FindingID: "old", Runs: 3})
	if status != string(model.ReproduceFailed) {
		t.Fatalf("legacy artifact status=%s", status)
	}
}
