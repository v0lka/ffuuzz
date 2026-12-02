package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

func TestAllFormalCampaignsAndArtifacts(t *testing.T) {
	for _, typ := range []model.FindingType{model.FindingLatencyRegression, model.FindingRegexMatch, model.FindingStatusCodeChange, model.FindingResponseSize, model.FindingHeaderChange, model.FindingResponseDiff, model.FindingConnectionError, model.FindingOpenRedirect, model.FindingReflection} {
		t.Run(string(typ), func(t *testing.T) {
			const probe = "https://redirect.invalid/ffuuzz_marker_123"
			var fixed atomic.Bool
			var badState atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/login" {
					http.SetCookie(w, &http.Cookie{Name: "sid", Value: "fresh", Path: "/"})
					w.Header().Set("X-Token", "fresh-token")
					return
				}
				cookie, err := r.Cookie("sid")
				if err != nil || cookie.Value != "fresh" || r.URL.Query().Get("token") != "fresh-token" {
					badState.Add(1)
					w.WriteHeader(401)
					return
				}
				candidate := r.Header.Get("X-Probe") == probe && !fixed.Load()
				w.Header().Set("Content-Security-Policy", "default-src 'self'")
				if candidate {
					switch typ {
					case model.FindingLatencyRegression:
						time.Sleep(180 * time.Millisecond)
					case model.FindingRegexMatch:
						_, _ = w.Write([]byte("fatal error"))
						return
					case model.FindingStatusCodeChange:
						w.WriteHeader(403)
					case model.FindingResponseSize:
						_, _ = w.Write([]byte(strings.Repeat("x", 500)))
						return
					case model.FindingHeaderChange:
						w.Header().Del("Content-Security-Policy")
					case model.FindingResponseDiff:
						_, _ = w.Write([]byte(`{"value":1,"debug":true}`))
						return
					case model.FindingConnectionError:
						conn, _, err := w.(http.Hijacker).Hijack()
						if err == nil {
							if tcp, ok := conn.(*net.TCPConn); ok {
								_ = tcp.SetLinger(0)
							}
							_ = conn.Close()
						}
						return
					case model.FindingOpenRedirect:
						w.Header().Set("Location", probe)
						w.WriteHeader(302)
						return
					case model.FindingReflection:
						_, _ = fmt.Fprint(w, probe)
						return
					}
				}
				_, _ = w.Write([]byte(`{"value":1}`))
			}))
			defer server.Close()
			cfg := model.AnomalyConfig{}
			switch typ {
			case model.FindingLatencyRegression:
				cfg.LatencyMultiplier = 3
				cfg.LatencyMinDeltaMs = 80
			case model.FindingRegexMatch:
				cfg.RegexPatterns = []string{"fatal", "panic"}
			case model.FindingStatusCodeChange:
				cfg.DetectStatusCodeChanges = true
			case model.FindingResponseSize:
				cfg.DetectResponseSize = true
			case model.FindingHeaderChange:
				cfg.DetectHeaderChanges = true
			case model.FindingResponseDiff:
				cfg.DetectDiff = true
			case model.FindingConnectionError:
				cfg.DetectConnectionResets = true
			case model.FindingOpenRedirect:
				cfg.DetectRedirects = true
			case model.FindingReflection:
				cfg.DetectReflections = true
				cfg.ReflectionMarker = "ffuuzz_marker_123"
			}
			dict := mutate.NewDictionary()
			dict.AddGlobal("X-Probe", []string{probe})
			pipeline := mutate.NewPipeline(model.MutationConfig{Headers: true, Header: []string{"dict_substitute"}, Intensity: 1}, mutate.PipelineResources{Dictionary: dict})
			session := model.RecordingSession{ID: "seed", Target: model.TargetInfo{Path: "/wrong-root"}, Entries: []model.Exchange{{RequestID: "prep", Request: model.RequestData{Method: "GET", Path: "/login"}}, {RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/target", Query: "token={{token}}", Headers: http.Header{"X-Probe": {"original"}}}}}}
			var seed int64
			found := false
			for seed = 0; seed < 1000; seed++ {
				out := pipeline.Mutate(model.CloneExchange(session.Entries[1]), rand.New(rand.NewSource(seed)), 1)
				if out.Exchange.Request.Headers["X-Probe"][0] == probe {
					found = true
					break
				}
			}
			if !found {
				t.Fatal("no probe seed")
			}
			dir := t.TempDir()
			var finding model.Finding
			var artifact model.Artifact
			status := model.FindingUnconfirmed
			creates := 0
			seen := map[string]bool{}
			worker := NewWorker(WorkerConfig{CampaignID: "formal-test", BaseURL: server.URL, ArtifactDir: dir, Pipeline: pipeline, Detector: anomaly.NewMultiDetector(cfg, zerolog.Nop()), AnomalyCfg: cfg, Triager: triage.NewTriager(), Replayer: replayer.New(nil, zerolog.Nop()), Campaigns: &mockCampaignStore{}, Logger: zerolog.Nop(), ReqTimeoutMs: 1000, TriageCfg: model.TriageConfig{ConfirmRuns: 3, EnableMinimization: true},
				Findings: &mockFindingStore{existsBySignatureFn: func(_ context.Context, _ string, sig string) (bool, error) { return seen[sig], nil }, createFn: func(_ context.Context, f model.Finding) error {
					finding = f
					status = f.Status
					creates++
					seen[f.Signature] = true
					return nil
				}, updateStatusFn: func(_ context.Context, _ string, s model.FindingStatus) error { status = s; return nil }}, Artifacts: &mockArtifactStore{createFn: func(_ context.Context, a model.Artifact) error { artifact = a; return nil }}, ExtractionRules: []replayer.ExtractionRule{{Name: "token", Source: "header", Header: "X-Token", Regex: "(.*)"}}, RecordedStatuses: map[string]int{endpoint.NewKey("GET", "/target").String(): 500}})
			source := engineSnapshot(t, []model.RecordingSession{session})
			worker.source = source
			task := SeedTask{Session: source.Index()[0], TargetExchange: 1, MutationSeed: seed, TargetEndpoint: endpoint.NewKey("GET", "/target")}
			worker.processTask(context.Background(), task)
			if source.Stats().CachedBytes != 0 {
				t.Fatal("oversize source lease survived formal controls/triage")
			}
			if creates != 1 || finding.Type != typ || status != model.FindingConfirmed || finding.Details.FormalEvidence == nil || finding.Reproducibility != 1 || finding.Minimized {
				t.Fatalf("finding=%+v status=%s creates=%d", finding, status, creates)
			}
			worker.processTask(context.Background(), task)
			if creates != 1 {
				t.Fatal("confirmed duplicate was not suppressed")
			}
			data, err := os.ReadFile(filepath.Join(dir, artifact.FilePath))
			if err != nil {
				t.Fatal(err)
			}
			var payload model.ArtifactPayload
			if err = json.Unmarshal(data, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.FormalControlSession == nil || payload.FormalAnomalyConfig == nil || len(payload.FormalExtractionRules) != 1 || payload.FailureCriterion.RuleID == "" || payload.FailureCriterion.FormalDetails == nil || payload.FailureCriterion.FormalDetails.FormalEvidence == nil || payload.MatchedExchangeIndex == nil || *payload.MatchedExchangeIndex != 1 {
				t.Fatal("incomplete formal artifact")
			}
			trace := payload.MutationTrace
			if trace == nil || trace.Version != 1 || trace.Stage != "generated_candidate" || len(trace.ChangesByExchange) != 2 || len(trace.ChangesByExchange[0]) != 0 || len(trace.ChangesByExchange[1]) == 0 || trace.RequestIDs[1] != "target" {
				t.Fatal("generated mutation trace lost on artifact persistence")
			}
			foundEdit := false
			for _, change := range trace.ChangesByExchange[1] {
				if change.Locator == "/request/headers/X-Probe" && change.OldValue == `["original"]` && change.NewValue == `["`+probe+`"]` && change.Mode == "semantic" && change.Category == "header" && change.Operator == "dict_substitute" {
					foundEdit = true
				}
			}
			if !foundEdit {
				t.Fatal("artifact does not preserve exact original and mutated values")
			}
			var reproduced string
			rw := NewReproduceWorker(&mockReproduceFindingStore{getByIDFn: func(context.Context, string) (*model.Finding, error) { return &finding, nil }, setReproduceStatusFn: func(_ context.Context, _ string, s string) error { reproduced = s; return nil }}, &mockReproduceArtifactStore{getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) { return &artifact, nil }}, dir, zerolog.Nop())
			rw.processJob(context.Background(), model.ReproductionAttempt{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", FindingID: finding.ID, Runs: 3})
			if reproduced != string(model.ReproduceConfirmed) {
				t.Fatalf("reproduction=%s", reproduced)
			}
			fixed.Store(true)
			rw.processJob(context.Background(), model.ReproductionAttempt{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", FindingID: finding.ID, Runs: 3})
			if reproduced != string(model.ReproduceNotReproduced) {
				t.Fatal("fixed target still confirms")
			}
			if badState.Load() != 0 || session.Entries[1].Request.Headers["X-Probe"][0] != "original" {
				t.Fatal("replay lost cookies/rules or mutated corpus")
			}
		})
	}
}

func TestFormalLegacyAndUnsupportedArtifactsCannotConfirm(t *testing.T) {
	dir := t.TempDir()
	data, _ := json.Marshal(model.ArtifactPayload{Target: model.TargetURL{BaseURL: "http://127.0.0.1:1"}})
	if err := os.WriteFile(filepath.Join(dir, "legacy.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	for _, typ := range []model.FindingType{model.FindingLatencyRegression, model.FindingRegexMatch, model.FindingStatusCodeChange, model.FindingResponseSize, model.FindingHeaderChange, model.FindingResponseDiff, model.FindingConnectionError, model.FindingOpenRedirect, model.FindingReflection, "UNSUPPORTED"} {
		status := ""
		rw := NewReproduceWorker(&mockReproduceFindingStore{getByIDFn: func(context.Context, string) (*model.Finding, error) {
			return &model.Finding{ID: "legacy", Type: typ}, nil
		}, setReproduceStatusFn: func(_ context.Context, _ string, s string) error { status = s; return nil }}, &mockReproduceArtifactStore{getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) {
			return &model.Artifact{FilePath: "legacy.json"}, nil
		}}, dir, zerolog.Nop())
		rw.processJob(context.Background(), model.ReproductionAttempt{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", FindingID: "legacy", Runs: 3})
		if status != string(model.ReproduceFailed) {
			t.Fatalf("%s legacy status=%s", typ, status)
		}
	}
}
