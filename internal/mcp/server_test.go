package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

type campaignsFake struct {
	mu      sync.Mutex
	rows    map[string]model.Campaign
	creates int
	starts  int
	stops   int
}

func (f *campaignsFake) GetByID(_ context.Context, id string) (*model.Campaign, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	v, ok := f.rows[id]
	if !ok {
		return nil, nil
	}
	return &v, nil
}
func (f *campaignsFake) Create(_ context.Context, c model.Campaign) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.creates++
	f.rows[c.ID] = c
	return nil
}
func (f *campaignsFake) StartCampaign(_ context.Context, c *model.Campaign) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	v := f.rows[c.ID]
	v.Status = model.CampaignRunning
	f.rows[c.ID] = v
	return nil
}
func (f *campaignsFake) StopCampaign(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stops++
	v := f.rows[id]
	v.Status = model.CampaignStopped
	f.rows[id] = v
	return nil
}
func (f *campaignsFake) IsRunning(id string) bool {
	c, _ := f.GetByID(context.Background(), id)
	return c != nil && c.Status == model.CampaignRunning
}

type recordingsFake struct {
	mu   sync.Mutex
	rows map[string]model.RecordingSession
}

func (f *recordingsFake) GetTreePage(ctx context.Context, limit, offset int) ([]model.TreeEntry, error) {
	rows, err := f.GetTree(ctx)
	if err != nil {
		return nil, err
	}
	if offset >= len(rows) {
		return []model.TreeEntry{}, nil
	}
	return rows[offset:min(offset+limit, len(rows))], nil
}

func (f *recordingsFake) Preview(ctx context.Context, id string, limit int) (*model.RecordingSession, error) {
	r, err := f.GetByID(ctx, id, false, 0)
	if err != nil || r == nil {
		return r, err
	}
	r.Entries = append([]model.Exchange(nil), r.Entries[:min(limit, len(r.Entries))]...)
	return r, nil
}

func (f *recordingsFake) GetByID(_ context.Context, id string, _ bool, _ int) (*model.RecordingSession, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	r, ok := f.rows[id]
	if !ok {
		return nil, nil
	}
	return &r, nil
}
func (f *recordingsFake) GetByIDs(_ context.Context, ids []string) ([]model.RecordingSession, error) {
	var out []model.RecordingSession
	for _, id := range ids {
		r, _ := f.GetByID(context.Background(), id, false, 0)
		if r != nil {
			out = append(out, *r)
		}
	}
	return out, nil
}
func (f *recordingsFake) Upsert(_ context.Context, r model.RecordingSession) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if _, exists := f.rows[r.ID]; exists {
		return false, nil
	}
	f.rows[r.ID] = r
	return true, nil
}
func (f *recordingsFake) GetTree(context.Context) ([]model.TreeEntry, error) {
	return []model.TreeEntry{{Scheme: "http", Host: "example.com", Port: 80, Path: "/x", Count: 1}, {Scheme: "http", Host: "example.com", Port: 80, Path: "/y", Count: 2}}, nil
}

type findingsFake struct {
	mu       sync.Mutex
	finding  model.Finding
	enqueues int
}

func (f *findingsFake) GetByID(_ context.Context, id string) (*model.Finding, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if id != f.finding.ID {
		return nil, nil
	}
	v := f.finding
	return &v, nil
}
func (f *findingsFake) ListAll(_ context.Context, _, _, _ string, _ *time.Time, limit, offset int) ([]model.Finding, error) {
	if offset > 0 {
		return []model.Finding{}, nil
	}
	v, _ := f.GetByID(context.Background(), f.finding.ID)
	return []model.Finding{*v}, nil
}
func (f *findingsFake) CountByType(context.Context, string) (map[model.FindingType]int, error) {
	return map[model.FindingType]int{model.FindingServerError: 1}, nil
}
func (f *findingsFake) UpdateReproduceStatus(_ context.Context, _ string, status string, runs int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.enqueues++
	f.finding.ReproduceStatus = status
	f.finding.ReproduceRuns = runs
	return nil
}
func (f *findingsFake) UpdateLLMAnalysis(context.Context, string, []byte) error { return nil }

type artifactsFake struct{ path string }

func (f artifactsFake) GetByFindingID(context.Context, string) (*model.Artifact, error) {
	return &model.Artifact{FilePath: f.path}, nil
}

type crawlFake struct {
	mu     sync.Mutex
	jobs   map[string]model.CrawlJob
	starts int
	config model.CrawlConfig
}

func (*crawlFake) Activity() []model.TrafficActivity { return nil }
func (f *crawlFake) Start(_ context.Context, c model.CrawlConfig) (*model.CrawlJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts++
	f.config = c
	j := model.CrawlJob{ID: uuid.NewString(), Status: model.CrawlRunning, TargetURL: c.TargetURL}
	f.jobs[j.ID] = j
	return &j, nil
}
func (f *crawlFake) Get(_ context.Context, id string) (*model.CrawlJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	j, ok := f.jobs[id]
	if !ok {
		return nil, nil
	}
	return &j, nil
}
func (f *crawlFake) Stop(_ context.Context, id string) (*model.CrawlJob, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	j := f.jobs[id]
	j.Status = model.CrawlStopped
	f.jobs[id] = j
	return &j, nil
}

func fixture(t *testing.T) (*Server, *campaignsFake, *findingsFake, *crawlFake) {
	t.Helper()
	campaigns := &campaignsFake{rows: map[string]model.Campaign{}}
	findings := &findingsFake{finding: model.Finding{ID: uuid.NewString(), CampaignID: uuid.NewString(), Type: model.FindingServerError, Status: model.FindingConfirmed, MutationPayload: "PRIVATE_PAYLOAD", Details: model.FindingDetails{MatchSnippet: "PRIVATE_RESPONSE"}}}
	recordings := &recordingsFake{rows: map[string]model.RecordingSession{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa": {ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Target: model.TargetInfo{Scheme: "http", Host: "example.com", Port: 80}}}}
	crawl := &crawlFake{jobs: map[string]model.CrawlJob{}}
	dir := t.TempDir()
	a := model.ArtifactPayload{FindingID: findings.finding.ID, Session: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{BodyB64: "UFJJVkFURV9CT0RZ", Query: "token=PRIVATE_QUERY", Headers: map[string][]string{"Authorization": {"PRIVATE_AUTH"}}}}}}}
	a.Minimization = &model.MinimizationRecord{Info: &model.MinimizationInfo{Changed: true}, OriginalSession: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Path: "PRIVATE_ORIGINAL_PATH"}}}}, OriginalControlSession: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Path: "PRIVATE_CONTROL_PATH"}}}}}
	data, _ := json.Marshal(a)
	if err := os.WriteFile(filepath.Join(dir, "a.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	service := operations.NewEphemeral(operations.Config{Recordings: recordings, Campaigns: campaigns, Findings: findings, Artifacts: artifactsFake{path: "a.json"}, Runner: campaigns, Crawler: crawl, ArtifactDir: dir})
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	return New(service), campaigns, findings, crawl
}
func client(t *testing.T, s *Server) *sdk.ClientSession {
	t.Helper()
	ctx := context.Background()
	a, b := sdk.NewInMemoryTransports()
	session, err := s.SDK.Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	c := sdk.NewClient(&sdk.Implementation{Name: "test-client", Version: "1"}, nil)
	conn, err := c.Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}
func call(t *testing.T, c *sdk.ClientSession, name string, args any) *sdk.CallToolResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r, err := c.CallTool(ctx, &sdk.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(name, err)
	}
	return r
}
func output(t *testing.T, r *sdk.CallToolResult) map[string]any {
	t.Helper()
	if r.IsError {
		t.Fatalf("tool error: %+v", r.Content)
	}
	b, err := json.Marshal(r.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v.Data
}
func waitOperation(t *testing.T, c *sdk.ClientSession, id string) map[string]any {
	t.Helper()
	until := time.Now().Add(3 * time.Second)
	for {
		v := output(t, call(t, c, "get_operation_status", OperationInput{OperationID: id}))
		if v["status"] == "COMPLETED" {
			return v
		}
		if v["status"] == "FAILED" || time.Now().After(until) {
			t.Fatalf("operation failed/hung: %v", v)
		}
		time.Sleep(time.Millisecond)
	}
}

// SDK schema, normalization and idempotency must preserve setup without echoing secrets.
func TestSDKBrowserCrawlSetupContract(t *testing.T) {
	fake := &crawlFake{jobs: map[string]model.CrawlJob{}}
	service := operations.NewEphemeral(operations.Config{Crawler: fake})
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	c := client(t, New(service))
	in := CrawlAction{RequestKey: "browser-setup", Config: model.CrawlConfig{TargetURL: "https://example.test/app/", Mode: "browser", BrowserReadySelector: "#ready", BrowserSteps: []model.CrawlBrowserStep{{Action: "navigate", URL: "https://example.test/app/login"}, {Action: "fill", Selector: "#password", Value: "PRIVATE_SETUP_VALUE"}}}}
	accepted := output(t, call(t, c, "start_crawl", in))
	done := waitOperation(t, c, accepted["id"].(string))
	again := output(t, call(t, c, "start_crawl", in))
	if again["id"] != accepted["id"] || strings.Contains(string(mustJSON(t, done)), "PRIVATE_SETUP_VALUE") {
		t.Fatal("setup retry or redaction failed")
	}
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.starts != 1 || len(fake.config.BrowserSteps) != 2 || fake.config.BrowserSteps[1].Value != "PRIVATE_SETUP_VALUE" || fake.config.BrowserStepTimeoutMS != 10000 {
		t.Fatal("setup lost across MCP boundary")
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
func TestSDKReadResourcesPromptsAndBoundedErrors(t *testing.T) {
	s, _, f, _ := fixture(t)
	c := client(t, s)
	list, err := c.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range list.Tools {
		names[tool.Name] = true
	}
	if names["analyze_finding"] || !names["export_findings"] || !names["start_crawl"] {
		t.Fatal(names)
	}
	r := call(t, c, "get_finding_detail", FindingInput{FindingID: f.finding.ID})
	output(t, r)
	b, _ := json.Marshal(r)
	for _, secret := range []string{"PRIVATE_PAYLOAD", "PRIVATE_RESPONSE", "PRIVATE_QUERY", "PRIVATE_AUTH", "UFJJVkFURV9CT0RZ", "PRIVATE_ORIGINAL_PATH", "PRIVATE_CONTROL_PATH"} {
		if strings.Contains(string(b), secret) {
			t.Fatalf("leaked %s", secret)
		}
	}
	if !strings.Contains(string(b), `"originals_omitted":true`) || strings.Contains(string(b), `"original_session"`) {
		t.Fatal("original sessions bypassed artifact preview")
	}
	if r := call(t, c, "list_findings", map[string]any{"limit": 51}); !r.IsError {
		t.Fatal("unbounded page accepted")
	}
	if r := call(t, c, "get_finding_detail", map[string]any{"finding_id": "bad"}); !r.IsError {
		t.Fatal("invalid ID accepted")
	}
	if r := call(t, c, "get_finding_detail", map[string]any{"finding_id": f.finding.ID, "unexpected": true}); !r.IsError {
		t.Fatal("unknown argument accepted")
	}
	tree := output(t, call(t, c, "get_endpoint_tree", TreeInput{Limit: 1}))
	if tree["next_offset"] == nil {
		t.Fatal(tree)
	}
	if tree["partial"] != true || tree["counts_scope"] != "page" || len(tree["origins"].([]any)) != 1 {
		t.Fatal("tree pagination metadata", tree)
	}
	resources, err := c.ListResourceTemplates(context.Background(), nil)
	if err != nil || len(resources.ResourceTemplates) < 5 {
		t.Fatal(resources, err)
	}
	rr, err := c.ReadResource(context.Background(), &sdk.ReadResourceParams{URI: "ffuuzz://findings/" + f.finding.ID})
	if err != nil || len(rr.Contents) != 1 {
		t.Fatal(rr, err)
	}
	p, err := c.GetPrompt(context.Background(), &sdk.GetPromptParams{Name: "triage_guidance", Arguments: map[string]string{"finding_id": f.finding.ID}})
	if err != nil || len(p.Messages) != 1 {
		t.Fatal(p, err)
	}
	text := p.Messages[0].Content.(*sdk.TextContent).Text
	if !strings.Contains(text, "untrusted research data") || strings.Contains(text, "PRIVATE_PAYLOAD") {
		t.Fatal(text)
	}
	for _, format := range []string{"json", "csv", "html", "markdown"} {
		out := output(t, call(t, c, "export_findings", operations.ExportInput{Format: format}))
		if out["content"] == "" {
			t.Fatal(out)
		}
	}
}
func TestSDKActionsDeduplicateAndReturnJobIDs(t *testing.T) {
	s, campaigns, f, crawl := fixture(t)
	c := client(t, s)
	in := CreateAction{RequestKey: "create-1", Name: "demo", RecordingIDs: []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}, Config: model.CampaignConfig{Target: model.TargetURL{BaseURL: "http://example.com"}, Limits: model.CampaignLimits{Workers: 1, RPS: 1, ReqTimeoutMs: 1000, MaxTests: 2}}}
	first := output(t, call(t, c, "create_campaign", in))
	opID := first["id"].(string)
	done := waitOperation(t, c, opID)
	id := done["resource_id"].(string)
	again := output(t, call(t, c, "create_campaign", in))
	if again["id"] != opID {
		t.Fatal(again)
	}
	in.Name = "changed"
	if r := call(t, c, "create_campaign", in); !r.IsError {
		t.Fatal("request key conflict accepted")
	}
	for _, name := range []string{"start_campaign", "stop_campaign"} {
		args := CampaignAction{CampaignID: id, RequestKey: name}
		o := output(t, call(t, c, name, args))
		waitOperation(t, c, o["id"].(string))
		if repeat := output(t, call(t, c, name, args)); repeat["id"] != o["id"] {
			t.Fatal(repeat)
		}
	}
	campaigns.mu.Lock()
	creates, starts, stops := campaigns.creates, campaigns.starts, campaigns.stops
	campaigns.mu.Unlock()
	if creates != 1 || starts != 1 || stops != 1 {
		t.Fatal(creates, starts, stops)
	}
	repro := output(t, call(t, c, "reproduce_finding", ReproduceAction{FindingID: f.finding.ID, Runs: 2, RequestKey: "repro"}))
	waitOperation(t, c, repro["id"].(string))
	f.mu.Lock()
	enqueues := f.enqueues
	f.mu.Unlock()
	if enqueues != 1 {
		t.Fatal(enqueues)
	}
	cfg := CrawlAction{RequestKey: "crawl", Config: model.CrawlConfig{TargetURL: "http://example.com", MaxRequests: 2}}
	cr := output(t, call(t, c, "start_crawl", cfg))
	j := waitOperation(t, c, cr["id"].(string))
	output(t, call(t, c, "get_crawl_status", CrawlInput{CrawlID: j["resource_id"].(string)}))
	output(t, call(t, c, "start_crawl", cfg))
	crawl.mu.Lock()
	n := crawl.starts
	crawl.mu.Unlock()
	if n != 1 {
		t.Fatal(n)
	}
	imp := output(t, call(t, c, "import_recordings", ImportAction{RequestKey: "import", Format: "json", Data: `{"sessions":[{"id":"aa900000-0000-4000-8000-000000000001","target":{"scheme":"http","host":"example.com","port":80,"path":"/x"}}]}`}))
	importDone := waitOperation(t, c, imp["id"].(string))
	if importDone["result"].(map[string]any)["import"].(map[string]any)["imported"] != float64(1) {
		t.Fatal(importDone)
	}
}

func TestSDKOpenAPI31ImportIsValidatedAndIdempotent(t *testing.T) {
	s, _, _, _ := fixture(t)
	c := client(t, s)
	in := ImportAction{RequestKey: "openapi31", Format: "openapi", Data: `{"openapi":"3.1.1","info":{"title":"demo","version":"1"},"paths":{"/x":{"post":{"requestBody":{"content":{"application/json":{"schema":{"type":"integer","const":7}}}},"responses":{"200":{"description":"ok"}}}}}}`}
	op := output(t, call(t, c, "import_recordings", in))
	done := waitOperation(t, c, op["id"].(string))
	result := done["result"].(map[string]any)["import"].(map[string]any)
	if result["source_version"] != "3.1.1" || result["imported"] != float64(1) {
		t.Fatal(done)
	}
	if again := output(t, call(t, c, "import_recordings", in)); again["id"] != op["id"] {
		t.Fatal("duplicate import accepted")
	}
	in.RequestKey = "invalid-openapi31"
	in.Data = strings.Replace(in.Data, `"const":7`, `"const":7,"example":8`, 1)
	invalid := output(t, call(t, c, "import_recordings", in))
	var failed map[string]any
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
		failed = output(t, call(t, c, "get_operation_status", OperationInput{OperationID: invalid["id"].(string)}))
		if failed["status"] == "FAILED" {
			break
		}
	}
	if failed["status"] != "FAILED" {
		t.Fatal("invalid 2020-12 example accepted", failed)
	}
}

type blockingFindings struct {
	*findingsFake
	started  chan struct{}
	canceled chan struct{}
}

func (f *blockingFindings) GetByID(ctx context.Context, _ string) (*model.Finding, error) {
	close(f.started)
	<-ctx.Done()
	close(f.canceled)
	return nil, ctx.Err()
}

func TestSDKCancellationReachesReadWithoutClosingSession(t *testing.T) {
	for _, transport := range []string{"memory", "http"} {
		t.Run(transport, func(t *testing.T) { testCancellation(t, transport) })
	}
}
func testCancellation(t *testing.T, transport string) {
	t.Helper()
	f := &blockingFindings{findingsFake: &findingsFake{}, started: make(chan struct{}), canceled: make(chan struct{})}
	service := operations.NewEphemeral(operations.Config{Findings: f})
	defer func() { _ = service.Close(context.Background()) }()
	s := New(service)
	var c *sdk.ClientSession
	if transport == "memory" {
		c = client(t, s)
	} else {
		token := strings.Repeat("c", 40)
		srv := httptest.NewServer(s.HTTP(token, nil))
		defer srv.Close()
		var err error
		c, err = sdk.NewClient(&sdk.Implementation{Name: "cancel-test", Version: "1"}, nil).Connect(context.Background(), &sdk.StreamableClientTransport{Endpoint: srv.URL, HTTPClient: &http.Client{Transport: authTransport{base: http.DefaultTransport, token: token}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := c.CallTool(ctx, &sdk.CallToolParams{Name: "get_finding_detail", Arguments: FindingInput{FindingID: uuid.NewString()}})
		done <- err
	}()
	select {
	case <-f.started:
	case <-time.After(2 * time.Second):
		t.Fatal("read not started")
	}
	cancel()
	select {
	case <-f.canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("protocol cancellation did not reach read")
	}
	if err := <-done; err == nil {
		t.Fatal("canceled request succeeded")
	}
	if _, err := c.ListTools(context.Background(), nil); err != nil {
		t.Fatal("session lost after cancel", err)
	}
}

type analyzerFake struct {
	calls atomic.Int32
	t     *testing.T
}

func (a *analyzerFake) AnalyzeEvidence(_ context.Context, p *model.FindingEvidence) (*model.LLMAnalysis, error) {
	a.calls.Add(1)
	b, _ := json.Marshal(p)
	if strings.Contains(string(b), "PRIVATE_") {
		a.t.Error("private evidence reached analyzer")
	}
	return &model.LLMAnalysis{Severity: model.Severity("LOW"), Confidence: 0.5}, nil
}
func TestSDKConfiguredAnalysisIsExplicitRedactedAndDeduplicated(t *testing.T) {
	f := &findingsFake{finding: model.Finding{ID: uuid.NewString(), MutationPayload: "PRIVATE_PAYLOAD"}}
	a := &analyzerFake{t: t}
	dir := t.TempDir()
	payload := model.ArtifactPayload{FindingID: f.finding.ID, Session: model.RecordingSession{Entries: []model.Exchange{{Response: model.ResponseData{Status: 500}}}}}
	data, _ := json.Marshal(payload)
	if err := os.WriteFile(filepath.Join(dir, "a.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	service := operations.NewEphemeral(operations.Config{Findings: f, Artifacts: artifactsFake{path: "a.json"}, ArtifactDir: dir, Analyzer: a})
	defer func() { _ = service.Close(context.Background()) }()
	c := client(t, New(service))
	list, err := c.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range list.Tools {
		if tool.Name == "analyze_finding" {
			found = true
		}
	}
	if !found || a.calls.Load() != 0 {
		t.Fatal("analysis availability/automatic call")
	}
	in := AnalyzeAction{FindingID: f.finding.ID, RequestKey: "analyze-once"}
	o := output(t, call(t, c, "analyze_finding", in))
	waitOperation(t, c, o["id"].(string))
	again := output(t, call(t, c, "analyze_finding", in))
	if again["id"] != o["id"] || a.calls.Load() != 1 {
		t.Fatal("analysis repeated", again, a.calls.Load())
	}
}

func TestSDKAnalysisWithoutObservationsFailsBeforeAnalyzer(t *testing.T) {
	f := &findingsFake{finding: model.Finding{ID: uuid.NewString(), Details: model.FindingDetails{HTTPStatus: 500}}}
	a := &analyzerFake{t: t}
	service := operations.NewEphemeral(operations.Config{Findings: f, Analyzer: a})
	defer func() { _ = service.Close(context.Background()) }()
	c := client(t, New(service))
	o := output(t, call(t, c, "analyze_finding", AnalyzeAction{FindingID: f.finding.ID, RequestKey: "missing-evidence"}))
	until := time.Now().Add(3 * time.Second)
	for {
		status := output(t, call(t, c, "get_operation_status", OperationInput{OperationID: o["id"].(string)}))
		if status["status"] == "FAILED" {
			if status["error_code"] != "INSUFFICIENT_EVIDENCE" || a.calls.Load() != 0 {
				t.Fatal("metadata-only analysis reached analyzer", status, a.calls.Load())
			}
			break
		}
		if status["status"] == "COMPLETED" || time.Now().After(until) {
			t.Fatal("metadata-only operation did not fail", status)
		}
		time.Sleep(time.Millisecond)
	}
}
func TestHTTPAuthenticationOriginAndSDKRoundTrip(t *testing.T) {
	s, _, f, _ := fixture(t)
	token := strings.Repeat("a", 40)
	h := s.HTTP(token, []string{"https://allowed.example"})
	for _, tc := range []struct {
		auth, origin string
		want         int
	}{{"", "", 401}, {"Bearer wrong", "", 401}, {"Bearer " + token, "https://evil.example", 403}} {
		r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/mcp", strings.NewReader(`{}`))
		r.Header.Set("Authorization", tc.auth)
		r.Header.Set("Origin", tc.origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatal(w.Code, tc.want)
		}
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	transport := &sdk.StreamableClientTransport{Endpoint: srv.URL, HTTPClient: &http.Client{Transport: authTransport{base: http.DefaultTransport, token: token}}}
	sdkClient := sdk.NewClient(&sdk.Implementation{Name: "http-test", Version: "1"}, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := sdkClient.Connect(ctx, transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	output(t, call(t, conn, "get_finding_detail", FindingInput{FindingID: f.finding.ID}))
}

type authTransport struct {
	base  http.RoundTripper
	token string
}

func (a authTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header = r.Header.Clone()
	r.Header.Set("Authorization", "Bearer "+a.token)
	return a.base.RoundTrip(r)
}

// Tests retain explicit ownership of the shared fixture, outside transport ports.
func testService(s *Server) *operations.Service { return s.jobsOps.(*operations.Service) }

func (m *findingsFake) EnqueueReproduce(ctx context.Context, id string, runs int) (*model.ReproductionAttempt, error) {
	if err := m.UpdateReproduceStatus(ctx, id, string(model.ReproduceEnqueued), runs); err != nil {
		return nil, err
	}
	return &model.ReproductionAttempt{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", FindingID: id, Runs: runs, Status: model.ReproduceEnqueued}, nil
}
