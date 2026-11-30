package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/xml"
	"io"
	"math/rand"
	"mime"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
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

// Fixtures parse real HTTP inputs independently of mutation names and traces.
// Each deliberately broken validation path has a bounded, corrected counterpart.
type httpAcceptanceCase struct {
	name      string
	exchange  model.Exchange
	mutations model.MutationConfig
	invalid   func(*http.Request, []byte) bool
	cors      bool
}

// Exercise campaign wiring, socket IO, confirmation, artifacts and reproduction.
// A selected deterministic seed is a regression case, not a discovery-rate metric.
func TestHTTPMutatorAcceptanceKnownApplications(t *testing.T) {
	for _, tc := range httpAcceptanceCases(t) {
		t.Run(tc.name, func(t *testing.T) {
			pipeline := newCampaignPipeline(tc.mutations)
			original := model.CloneExchange(tc.exchange)
			if httpAcceptanceInvalid(t, tc, original) {
				t.Fatal("the application's recorded request must be valid")
			}
			var candidate mutate.MutationResult
			var seed int64
			for ; seed < 128; seed++ {
				candidate = pipeline.Mutate(model.CloneExchange(original), rand.New(rand.NewSource(seed)), 1)
				if candidate.Status == mutate.MutationApplied && httpAcceptanceInvalid(t, tc, candidate.Exchange) {
					break
				}
			}
			if seed == 128 {
				t.Fatal("no bounded deterministic mutation reaches the fixture's invalid-input branch")
			}

			// Bind only to loopback; corrected targets reject invalid inputs normally.
			var fixed atomic.Bool
			var requests, probes atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				body, err := io.ReadAll(io.LimitReader(r.Body, 2<<20))
				if err != nil {
					http.Error(w, "request read failed", http.StatusBadRequest)
					return
				}
				invalid := tc.invalid(r, body)
				if invalid {
					probes.Add(1)
				}
				w.Header().Set("Content-Type", "application/json")
				if tc.cors {
					origin := "https://trusted.example.invalid"
					if invalid && !fixed.Load() {
						origin = r.Header.Get("Origin")
					}
					w.Header().Set("Access-Control-Allow-Origin", origin)
					w.Header().Set("Access-Control-Allow-Credentials", "true")
				} else if invalid {
					if fixed.Load() {
						w.WriteHeader(http.StatusBadRequest)
					} else {
						w.WriteHeader(http.StatusInternalServerError)
					}
					_, _ = io.WriteString(w, `{"error":"invalid input"}`)
					return
				}
				_, _ = io.WriteString(w, `{"ok":true}`)
			}))
			defer srv.Close()
			cfg := model.AnomalyConfig{Detect5xx: true}
			wantType := model.FindingServerError
			if tc.cors {
				cfg = model.AnomalyConfig{DetectHeaderChanges: true}
				wantType = model.FindingHeaderChange
			}
			session := model.RecordingSession{ID: "acceptance-" + tc.name, Entries: []model.Exchange{original}}
			before := requests.Load()
			run := runHTTPAcceptance(t, srv.URL, session, pipeline, nil, cfg, seed, false)
			if len(run.findings) != 1 {
				t.Fatalf("known failure produced %d findings, want exactly one", len(run.findings))
			}
			finding := run.findings[0]
			if finding.Type != wantType || run.status[finding.ID] != model.FindingConfirmed || finding.Reproducibility != 1 {
				t.Fatalf("known failure not confirmed: type=%s status=%s reproducibility=%v", finding.Type, run.status[finding.ID], finding.Reproducibility)
			}
			if run.stats.RequestsSent != requests.Load()-before || run.stats.MutationsApplied != 1 {
				t.Fatalf("wire counters disagree: %+v, server requests=%d", run.stats, requests.Load()-before)
			}
			if probes.Load() < 4 {
				t.Fatal("confirmation did not actually send the mutated request")
			}

			// Evidence must retain the exact generated request and unchanged seed.
			artifact := run.artifacts[finding.ID]
			data, err := os.ReadFile(filepath.Join(run.dir, artifact.FilePath))
			if err != nil {
				t.Fatal(err)
			}
			var payload model.ArtifactPayload
			if err := json.Unmarshal(data, &payload); err != nil {
				t.Fatal(err)
			}
			// Empty and absent header maps have the same wire representation.
			wantRequest := model.CloneExchange(candidate.Exchange).Request
			if len(wantRequest.Headers) == 0 {
				wantRequest.Headers = nil
			}
			if len(payload.Session.Entries) != 1 || !reflect.DeepEqual(payload.Session.Entries[0].Request, wantRequest) {
				t.Fatal("artifact request differs from the generated and transmitted candidate")
			}
			if payload.MutationTrace == nil || len(payload.MutationTrace.ChangesByExchange) != 1 ||
				len(payload.MutationTrace.ChangesByExchange[0]) == 0 {
				t.Fatal("artifact lost mutation provenance")
			}
			if !reflect.DeepEqual(original, tc.exchange) {
				t.Fatal("campaign mutated its source recording")
			}
			if tc.cors && (finding.Details.HeaderName != "Access-Control-Allow-Origin" || finding.Details.CORSOrigin == "" || !finding.Details.CORSCredentialsSent) {
				t.Fatal("CORS finding lost origin or transmitted credential context")
			}
			if httpAcceptanceReproduce(t, run, finding) != string(model.ReproduceConfirmed) {
				t.Fatal("saved evidence did not reproduce the known failure")
			}

			// A fix must invalidate the old proof and allow a new clean run.
			fixed.Store(true)
			if httpAcceptanceReproduce(t, run, finding) != string(model.ReproduceNotReproduced) {
				t.Fatal("a corrected target still confirms old evidence")
			}
			beforeProbes := probes.Load()
			clean := runHTTPAcceptance(t, srv.URL, session, pipeline, nil, cfg, seed, false)
			if len(clean.findings) != 0 || probes.Load() == beforeProbes || clean.stats.MutationsApplied != 1 {
				t.Fatalf("corrected target result is not clean or the probe was skipped: findings=%d stats=%+v", len(clean.findings), clean.stats)
			}
			t.Logf("seed=%d operator=%s: confirmed, artifact replayed, fix rejected, clean rerun", seed, strings.Join(candidate.Operators, ","))
		})
	}
}

// Model application contracts, rather than recognizing particular payload strings.
func httpAcceptanceCases(t *testing.T) []httpAcceptanceCase {
	t.Helper()
	exchange := func(method, path, ct, body string) model.Exchange {
		ex := model.Exchange{RequestID: "target", Request: model.RequestData{Method: method, Path: path}}
		if ct != "" {
			ex.Request.Headers = http.Header{"Content-Type": {ct}}
		}
		if body != "" {
			ex.Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte(body))
		}
		return ex
	}
	header := exchange("GET", "/headers", "", "")
	header.Request.Headers = http.Header{"X-Required": {"present"}}
	param := exchange("GET", "/lookup", "", "")
	param.Request.Query = "id=7"
	auth := exchange("POST", "/transfer", "", "")
	auth.Request.Headers = http.Header{"Cookie": {"sid=fixture"}, "X-CSRF-Token": {"csrf-fixture"}}
	cors := exchange("GET", "/private", "", "")
	cors.Request.Headers = http.Header{"Origin": {"https://trusted.example.invalid"}, "Cookie": {"sid=fixture"}}
	schema := exchange("GET", "/page", "", "")
	schema.Request.Query = "limit=10"
	schema.Request.SchemaHints = []model.ParameterHint{{Location: "query", Name: "limit", Type: "integer", OriginalValue: "10"}}
	var form bytes.Buffer
	writer := multipart.NewWriter(&form)
	part, err := writer.CreateFormFile("upload", "sample.txt")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(part, "fixture"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return []httpAcceptanceCase{
		{name: "uri", exchange: exchange("GET", "/api/items/7", "", ""),
			mutations: model.MutationConfig{PathQuery: true, URI: []string{"path_segment"}, Intensity: 1},
			invalid: func(r *http.Request, _ []byte) bool {
				parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
				if len(parts) != 3 || parts[0] != "api" || parts[1] != "items" {
					return true
				}
				id, err := strconv.Atoi(parts[2])
				return err != nil || id < 1 || id > 100
			}},
		{name: "header", exchange: header,
			mutations: model.MutationConfig{Headers: true, Header: []string{"remove"}, Intensity: 1},
			invalid:   func(r *http.Request, _ []byte) bool { return r.Header.Get("X-Required") == "" }},
		{name: "json", exchange: exchange("POST", "/count", "application/json", `{"count":2}`),
			mutations: model.MutationConfig{JSONBody: true, JSON: []string{"type_substitute"}, Intensity: 1},
			invalid: func(_ *http.Request, body []byte) bool {
				var value struct{ Count int }
				return json.Unmarshal(body, &value) != nil || value.Count < 1 || value.Count > 8
			}},
		{name: "param", exchange: param,
			mutations: model.MutationConfig{Params: true, Param: []string{"remove"}, Intensity: 1},
			invalid: func(r *http.Request, _ []byte) bool {
				id, err := strconv.Atoi(r.URL.Query().Get("id"))
				return err != nil || id < 1
			}},
		{name: "primitive", exchange: exchange("POST", "/binary", "application/octet-stream", "FFZ0"),
			mutations: model.MutationConfig{PrimitiveBody: true, Primitive: []string{"bitflip"}, Intensity: 1},
			invalid:   func(_ *http.Request, body []byte) bool { return !bytes.Equal(body, []byte("FFZ0")) }},
		{name: "xml", exchange: exchange("POST", "/profile", "application/xml", `<profile><name>reader</name></profile>`),
			mutations: model.MutationConfig{XMLBody: true, XML: []string{"element_duplicate"}, Intensity: 1},
			invalid: func(_ *http.Request, body []byte) bool {
				var value struct {
					XMLName xml.Name `xml:"profile"`
					Names   []string `xml:"name"`
				}
				return xml.Unmarshal(body, &value) != nil || len(value.Names) != 1
			}},
		{name: "multipart", exchange: exchange("POST", "/upload", writer.FormDataContentType(), form.String()),
			mutations: model.MutationConfig{MultipartBody: true, Multipart: []string{"part_duplicate"}, Intensity: 1},
			invalid: func(r *http.Request, body []byte) bool {
				_, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
				if err != nil || params["boundary"] == "" {
					return true
				}
				reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
				count := 0
				for {
					part, err := reader.NextPart()
					if err == io.EOF {
						return count != 1
					}
					if err != nil || part.FormName() != "upload" {
						return true
					}
					count++
					if _, err := io.Copy(io.Discard, part); err != nil {
						return true
					}
				}
			}},
		{name: "auth", exchange: auth,
			mutations: model.MutationConfig{Auth: true, AuthOps: []string{"csrf_remove"}, Intensity: 1},
			invalid: func(r *http.Request, _ []byte) bool {
				_, err := r.Cookie("sid")
				return err != nil || r.Header.Get("X-CSRF-Token") == ""
			}},
		{name: "cors", exchange: cors, cors: true,
			mutations: model.MutationConfig{CORS: true, CORSOps: []string{"origin_untrusted"}, Intensity: 1},
			invalid: func(r *http.Request, _ []byte) bool {
				return r.Header.Get("Origin") != "https://trusted.example.invalid"
			}},
		{name: "encoding", exchange: exchange("POST", "/text", "text/plain", "readable"),
			mutations: model.MutationConfig{Encoding: true, AllowMalformedEncoding: true, EncodingOps: []string{"null_raw"}, Intensity: 1},
			invalid:   func(_ *http.Request, body []byte) bool { return bytes.IndexByte(body, 0) >= 0 }},
		{name: "graphql", exchange: exchange("POST", "/graphql", "application/json", `{"query":"{ user { name } }"}`),
			mutations: model.MutationConfig{GraphQL: true, GraphQLOps: []string{"batch"}, Intensity: 1},
			invalid: func(_ *http.Request, body []byte) bool {
				var envelope struct{ Query string }
				return json.Unmarshal(body, &envelope) != nil || envelope.Query == ""
			}},
		{name: "grammar", exchange: exchange("POST", "/role", "application/json", `{"role":"reader"}`),
			mutations: model.MutationConfig{Grammar: true, GrammarOps: []string{"custom"}, GrammarBNF: `<start> ::= "unsupported-role"`, Intensity: 1},
			invalid: func(_ *http.Request, body []byte) bool {
				var value struct{ Role string }
				return json.Unmarshal(body, &value) != nil || value.Role != "reader" && value.Role != "editor"
			}},
		{name: "schema", exchange: schema,
			mutations: model.MutationConfig{SchemaAware: true, Intensity: 1},
			invalid: func(r *http.Request, _ []byte) bool {
				limit, err := strconv.Atoi(r.URL.Query().Get("limit"))
				return err != nil || limit < 1 || limit > 100
			}},
	}
}

// Preselect only bounded, applicable mutations; do not send selection probes.
func httpAcceptanceInvalid(t *testing.T, tc httpAcceptanceCase, ex model.Exchange) bool {
	t.Helper()
	body, err := base64.StdEncoding.DecodeString(ex.Request.BodyB64)
	if err != nil {
		t.Fatal(err)
	}
	target := "http://fixture.invalid" + ex.Request.Path
	if ex.Request.Query != "" {
		target += "?" + ex.Request.Query
	}
	req := httptest.NewRequest(ex.Request.Method, target, bytes.NewReader(body))
	// Match net/http's received-header canonicalization in the local oracle.
	for name, values := range ex.Request.Headers {
		for _, value := range values {
			req.Header.Add(name, value)
		}
	}
	return tc.invalid(req, body)
}

// Retain store boundaries while exercising real replay and on-disk evidence.
type httpAcceptanceRun struct {
	findings  []model.Finding
	status    map[string]model.FindingStatus
	artifacts map[string]model.Artifact
	dir       string
	stats     model.ExecutionStats
}

func runHTTPAcceptance(t *testing.T, target string, session model.RecordingSession, pipeline *mutate.Pipeline,
	sequence *mutate.SeqMutator, cfg model.AnomalyConfig, seed int64, sessionMode bool, dependencyInference ...bool,
) *httpAcceptanceRun {
	t.Helper()
	run := &httpAcceptanceRun{status: map[string]model.FindingStatus{}, artifacts: map[string]model.Artifact{}, dir: t.TempDir()}
	tracker := &executionTracker{}
	rep := replayer.New(nil, zerolog.Nop())
	rep.Traffic = &replayer.TrafficPolicy{Observe: tracker.request}
	worker := NewWorker(WorkerConfig{
		CampaignID: "http-acceptance", BaseURL: target, ArtifactDir: run.dir,
		Pipeline: pipeline, SeqMutator: sequence,
		DependencyInference: len(dependencyInference) > 0 && dependencyInference[0],
		Detector:            anomaly.NewMultiDetector(cfg, zerolog.Nop()), AnomalyCfg: cfg,
		Triager: triage.NewTriager(), Replayer: rep, Campaigns: &mockCampaignStore{},
		Logger: zerolog.Nop(), ReqTimeoutMs: 1000, TriageCfg: model.TriageConfig{ConfirmRuns: 3, EnableMinimization: len(dependencyInference) > 1 && dependencyInference[1]},
		execution: tracker,
		Findings: &mockFindingStore{
			createFn: func(_ context.Context, f model.Finding) error {
				run.findings = append(run.findings, f)
				run.status[f.ID] = f.Status
				return nil
			},
			updateStatusFn: func(_ context.Context, id string, status model.FindingStatus) error {
				run.status[id] = status
				return nil
			}},
		Artifacts: &mockArtifactStore{createFn: func(_ context.Context, a model.Artifact) error {
			run.artifacts[a.FindingID] = a
			return nil
		}},
		OnPersistenceError: func(err error) { t.Errorf("evidence persistence failed: %v", err) },
	})
	worker.processTask(context.Background(), SeedTask{
		Session: session, TargetExchange: len(session.Entries) - 1,
		TargetEndpoint: endpoint.KeyFromExchange(session.Entries[len(session.Entries)-1]),
		MutationSeed:   seed, SessionMode: sessionMode,
	})
	run.stats = tracker.snapshot()
	return run
}

// Reproduction uses the saved candidate/control and the unchanged triage code.
func httpAcceptanceReproduce(t *testing.T, run *httpAcceptanceRun, finding model.Finding) string {
	t.Helper()
	var status string
	worker := NewReproduceWorker(&mockReproduceFindingStore{
		getByIDFn:            func(context.Context, string) (*model.Finding, error) { return &finding, nil },
		setReproduceStatusFn: func(_ context.Context, _ string, value string) error { status = value; return nil },
	}, &mockReproduceArtifactStore{getByFindingIDFn: func(context.Context, string) (*model.Artifact, error) {
		artifact := run.artifacts[finding.ID]
		return &artifact, nil
	}}, run.dir, zerolog.Nop())
	worker.processJob(context.Background(), model.ReproductionAttempt{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", FindingID: finding.ID, Runs: 3})
	return status
}
