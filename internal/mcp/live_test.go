package mcp

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"

	"ffuuzz/internal/db"
	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

// This opt-in acceptance test uses only an explicitly named disposable database.
// Normal unit-test runs never connect to the user's configured application DB.
func TestLiveStdioPostgresLifecycle(t *testing.T) {
	binary, dsn := os.Getenv("FFUUZZ_MCP_TEST_BINARY"), os.Getenv("FFUUZZ_MCP_TEST_DSN")
	if binary == "" || dsn == "" {
		t.Skip("set FFUUZZ_MCP_TEST_BINARY and FFUUZZ_MCP_TEST_DSN for live acceptance")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Path != "/ffuuzz_mcp_acceptance" || u.Hostname() != "127.0.0.1" {
		t.Fatal("live acceptance requires a dedicated local ffuuzz_mcp_acceptance database")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	progressUpdates := make(chan sdk.ProgressNotificationParams, 32)
	clientOptions := &sdk.ClientOptions{ProgressNotificationHandler: func(_ context.Context, req *sdk.ProgressNotificationClientRequest) { progressUpdates <- *req.Params }}
	dir := t.TempDir()
	artifacts := filepath.Join(dir, "artifacts")
	var requests atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><a href="/next">next</a></html>`))
	}))
	defer target.Close()
	origin, _ := url.Parse(target.URL)
	port, _ := strconv.Atoi(origin.Port())
	start := func() *sdk.ClientSession {
		t.Helper()
		cmd := exec.CommandContext(ctx, binary, "mcp", "-d", dsn, "-o", artifacts, "-cert-memory-only")
		cmd.Dir = dir // no project .env or certificate files are read
		for _, env := range os.Environ() {
			if !strings.HasPrefix(env, "FFUUZZ_") {
				cmd.Env = append(cmd.Env, env)
			}
		}
		cmd.Env = append(cmd.Env, "FFUUZZ_LLM_ENABLED=false")
		log, err := os.CreateTemp(dir, "stderr-*.log")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = log.Close() })
		cmd.Stderr = log
		c := sdk.NewClient(&sdk.Implementation{Name: "live-acceptance", Version: "1"}, clientOptions)
		session, err := c.Connect(ctx, &sdk.CommandTransport{Command: cmd, TerminateDuration: 3 * time.Second}, &sdk.ClientSessionOptions{ProtocolVersion: "2025-11-25"})
		if err != nil {
			b, _ := os.ReadFile(log.Name())
			t.Fatalf("stdio connect: %v; stderr: %s", err, b)
		}
		return session
	}
	c := start()
	defer func() {
		if c != nil {
			_ = c.Close()
		}
	}()
	database, err := sqlx.Connect("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()
	var version int
	if err := database.GetContext(ctx, &version, `SELECT version FROM schema_migrations WHERE NOT dirty`); err != nil || version < 25 {
		t.Fatalf("migration: %d %v", version, err)
	}
	// Import through the real CLI, then verify descriptor persistence after restart.
	protoArgs := protoAction{RequestKey: uuid.NewString(), Files: []grpcschema.Source{{Name: "live.proto", Content: unaryHealthProto}}}
	protoReceipt := output(t, call(t, c, "import_proto", protoArgs))
	protoDone := waitOperation(t, c, protoReceipt["id"].(string))
	schemaID := protoDone["resource_id"].(string)
	protoView := output(t, call(t, c, "get_grpc_schema", grpcSchemaInput{SchemaID: schemaID}))
	if protoView["method_count"] != float64(1) {
		t.Fatal(protoView)
	}
	// Replay through stdio and persist only a bounded, redacted summary.
	grpcTarget, grpcRequests := unaryHealthTarget(t)
	grpcArgs := operations.GRPCReplayAction{RequestKey: uuid.NewString(), Request: model.GRPCReplayInput{SchemaID: schemaID, TargetURL: grpcTarget, Method: "/grpc.health.v1.Health/Check", RequestJSON: `{"service":"LIVE_PRIVATE_INPUT"}`, Metadata: map[string][]string{"authorization": {"Bearer LIVE_PRIVATE_GRPC_AUTH"}}}}
	grpcReceipt := output(t, call(t, c, "replay_grpc", grpcArgs))
	assertUnaryReceipt(t, waitOperation(t, c, grpcReceipt["id"].(string)))
	nativeIDs := nativeAcceptance(t, c)
	seedID := uuid.NewString()
	seed := model.RecordingSession{ID: seedID, SchemaVersion: 2, CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Host: origin.Hostname(), Port: port, Path: "/"}, Entries: []model.Exchange{{RequestID: "seed", StartedAt: time.Now().UTC(), Request: model.RequestData{Method: "GET", Path: "/", Headers: map[string][]string{"Authorization": {"LIVE_PRIVATE_AUTH"}}}, Response: model.ResponseData{Status: 200}}}}
	data, _ := json.Marshal(map[string]any{"sessions": []model.RecordingSession{seed}})
	importArgs := ImportAction{RequestKey: uuid.NewString(), Format: "json", Data: string(data)}
	importReceipt := output(t, call(t, c, "import_recordings", importArgs))
	importDone := waitOperation(t, c, importReceipt["id"].(string))
	if importDone["result"].(map[string]any)["import"].(map[string]any)["imported"] != float64(1) {
		t.Fatal(importDone)
	}
	create := CreateAction{RequestKey: uuid.NewString(), Name: "MCP live acceptance", RecordingIDs: []string{seedID}, Config: model.CampaignConfig{Target: model.TargetURL{BaseURL: target.URL}, Limits: model.CampaignLimits{Workers: 1, RPS: 5, ReqTimeoutMs: 1000, MaxTests: 100, DurationSec: 30}}}
	receipt := output(t, call(t, c, "create_campaign", create))
	done := waitOperation(t, c, receipt["id"].(string))
	id := done["resource_id"].(string)
	started := output(t, call(t, c, "start_campaign", CampaignAction{CampaignID: id, RequestKey: uuid.NewString()}))
	waitOperation(t, c, started["id"].(string))
	deadline := time.Now().Add(5 * time.Second)
	for requests.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if requests.Load() == 0 {
		t.Fatal("engine did not reach the local test target")
	}
	observed := output(t, call(t, c, "get_campaign_status", CampaignInput{CampaignID: id}))
	runID, _ := observed["campaign"].(map[string]any)["active_run_id"].(string)
	if runID == "" {
		t.Fatal("campaign status omitted the cancellable run identity")
	}
	// Observe the real engine over stdio without tying its lifetime to the watch.
	assertLiveProgressCancellation(t, c, progressUpdates, id)
	stopped := output(t, call(t, c, "stop_campaign", CampaignAction{CampaignID: id, RunID: runID, RequestKey: uuid.NewString()}))
	waitOperation(t, c, stopped["id"].(string))
	// A stored finding and artifact exercise real DB decoding and confined reads.
	finding := model.Finding{ID: uuid.NewString(), CampaignID: id, Type: model.FindingServerError, Status: model.FindingConfirmed, Signature: uuid.NewString(), Method: "GET", Endpoint: "/", CreatedAt: time.Now().UTC(), SeedRecordingID: seedID, MutationPayload: "LIVE_PRIVATE_PAYLOAD"}
	// Derived traffic values must remain private after real JSONB persistence.
	finding.Details = model.FindingDetails{HTTPStatus: 500, ObservedHeaderValue: "LIVE_PRIVATE_HEADER", BaselineHeaderValue: "LIVE_PRIVATE_BASELINE", ReflectionContext: "LIVE_PRIVATE_CONTEXT", ReflectedInput: "LIVE_PRIVATE_INPUT", RegexPattern: "LIVE_PRIVATE_PATTERN", NewJSONKeys: []string{"LIVE_PRIVATE_DYNAMIC_KEY"}}
	if err := db.NewFindingStore(database, zerolog.Nop()).Create(ctx, finding); err != nil {
		t.Fatal(err)
	}
	payload := model.ArtifactPayload{FindingID: finding.ID, Session: seed, FailureCriterion: model.FailureCriterion{FormalDetails: &finding.Details}}
	b, _ := json.Marshal(payload)
	if err := os.WriteFile(filepath.Join(artifacts, "live.json"), b, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := database.ExecContext(ctx, `INSERT INTO artifacts (finding_id,file_path) VALUES ($1,'live.json')`, finding.ID); err != nil {
		t.Fatal(err)
	}
	preview := call(t, c, "get_finding_detail", FindingInput{FindingID: finding.ID})
	view := output(t, preview)
	if view["artifact"].(map[string]any)["available"] != true {
		t.Fatal(view)
	}
	if strings.Contains(string(mustJSON(t, preview)), "LIVE_PRIVATE_") {
		t.Fatal("stdio finding preview leaked derived traffic")
	}
	for _, kind := range []string{"findings", "artifacts", "recordings"} {
		resourceID := finding.ID
		if kind == "recordings" {
			resourceID = seedID
		}
		resource, err := c.ReadResource(ctx, &sdk.ReadResourceParams{URI: "ffuuzz://" + kind + "/" + resourceID})
		if err != nil || strings.Contains(string(mustJSON(t, resource)), "LIVE_PRIVATE_") {
			t.Fatal("stdio resource leaked traffic", kind, err)
		}
	}
	for _, name := range []string{"analyze_finding", "triage_guidance"} {
		prompt, err := c.GetPrompt(ctx, &sdk.GetPromptParams{Name: name, Arguments: map[string]string{"finding_id": finding.ID}})
		if err != nil || strings.Contains(string(mustJSON(t, prompt)), "LIVE_PRIVATE_") {
			t.Fatal("stdio prompt leaked traffic", name, err)
		}
	}
	for _, format := range []string{"json", "csv", "html", "markdown"} {
		out := output(t, call(t, c, "export_findings", operations.ExportInput{Filter: operations.FindingFilter{CampaignID: id}, Format: format}))
		if strings.Contains(out["content"].(string), "LIVE_PRIVATE_") {
			t.Fatal("export leaked traffic")
		}
	}
	repro := output(t, call(t, c, "reproduce_finding", ReproduceAction{FindingID: finding.ID, Runs: 1, RequestKey: uuid.NewString()}))
	waitOperation(t, c, repro["id"].(string))
	output(t, call(t, c, "get_endpoint_tree", TreeInput{Limit: 1}))
	noRobots := false
	crawl := output(t, call(t, c, "start_crawl", CrawlAction{RequestKey: uuid.NewString(), Config: model.CrawlConfig{TargetURL: target.URL, MaxRequests: 3, DurationSec: 5, RespectRobots: &noRobots}}))
	crawlDone := waitOperation(t, c, crawl["id"].(string))
	job := output(t, call(t, c, "get_crawl_status", CrawlInput{CrawlID: crawlDone["resource_id"].(string)}))
	if job["id"] == nil {
		t.Fatal(job)
	}
	// Crash recovery retains uncertain receipts without replaying their effects.
	pendingID := uuid.NewString()
	if _, err := database.ExecContext(ctx, `INSERT INTO operation_requests (id,kind,key_hash,fingerprint,status,created_at,updated_at) VALUES ($1,'test',$2,$2,'RUNNING',NOW(),NOW())`, pendingID, pendingID); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c = nil
	c = start()
	protoAgain := output(t, call(t, c, "import_proto", protoArgs))
	if protoAgain["id"] != protoReceipt["id"] || protoAgain["resource_id"] != schemaID {
		t.Fatal("restart lost proto receipt", protoAgain)
	}
	output(t, call(t, c, "get_grpc_schema", grpcSchemaInput{SchemaID: schemaID}))
	grpcAgain := output(t, call(t, c, "replay_grpc", grpcArgs))
	if grpcAgain["id"] != grpcReceipt["id"] || grpcRequests.Load() != 1 {
		t.Fatal("restart repeated a gRPC call", grpcAgain, grpcRequests.Load())
	}
	repeated := output(t, call(t, c, "create_campaign", create))
	if repeated["id"] != receipt["id"] || repeated["resource_id"] != id {
		t.Fatal("restart lost idempotency", repeated)
	}
	importAgain := output(t, call(t, c, "import_recordings", importArgs))
	if importAgain["id"] != importReceipt["id"] || importAgain["result"] == nil {
		t.Fatal("restart lost import result", importAgain)
	}
	recovered := output(t, call(t, c, "get_operation_status", OperationInput{OperationID: pendingID}))
	if recovered["status"] != "INTERRUPTED" || recovered["error_code"] != "RESTARTED" {
		t.Fatal(recovered)
	}
	interrupted := output(t, call(t, c, "watch_progress", operations.ProgressInput{Kind: "operation", ID: pendingID}))
	if interrupted["snapshot"].(map[string]any)["terminal"] != true {
		t.Fatal("recovered receipt kept the observer running", interrupted)
	}
	var count int
	if err := database.GetContext(ctx, &count, `SELECT COUNT(*) FROM campaigns WHERE id=$1`, id); err != nil || count != 1 {
		t.Fatal("duplicate campaign", count, err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c = nil
	// Exercise CLI wiring and Gin's response writer with a real HTTP process.
	address := func() string {
		t.Helper()
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		addr := l.Addr().String()
		_ = l.Close()
		return addr
	}
	apiAddress, proxyAddress := address(), address()
	token := uuid.NewString() + uuid.NewString()
	cmd := exec.CommandContext(ctx, binary, "serve", "-d", dsn, "-o", artifacts, "-cert-memory-only", "-a", apiAddress, "-p", proxyAddress)
	cmd.Dir = dir
	for _, env := range os.Environ() {
		if !strings.HasPrefix(env, "FFUUZZ_") {
			cmd.Env = append(cmd.Env, env)
		}
	}
	cmd.Env = append(cmd.Env, "FFUUZZ_LLM_ENABLED=false", "FFUUZZ_MCP_TOKEN="+token)
	log, err := os.CreateTemp(dir, "http-*.log")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = log.Close() }()
	cmd.Stderr = log
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	processWaited := false
	defer func() {
		if !processWaited {
			_ = cmd.Process.Signal(syscall.SIGTERM)
			_ = cmd.Wait()
		}
	}()
	endpoint := "http://" + apiAddress + "/mcp"
	var httpClient *sdk.ClientSession
	until := time.Now().Add(5 * time.Second)
	for {
		connectCtx, stop := context.WithTimeout(ctx, time.Second)
		httpClient, err = sdk.NewClient(&sdk.Implementation{Name: "live-http", Version: "1"}, clientOptions).Connect(connectCtx, &sdk.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{Transport: authTransport{base: http.DefaultTransport, token: token}}}, nil)
		stop()
		if err == nil {
			break
		}
		if time.Now().After(until) {
			t.Fatal("live HTTP initialization", err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	defer func() { _ = httpClient.Close() }()
	// REST and authenticated MCP share the same schema store and validation.
	for kind, id := range nativeIDs {
		output(t, call(t, httpClient, "get_grpc_"+kind, grpcObjectInput{ID: id}))
	}
	nativeAcceptance(t, httpClient, "http://"+apiAddress)
	output(t, call(t, httpClient, "get_grpc_schema", grpcSchemaInput{SchemaID: schemaID}))
	protoBody, _ := json.Marshal(grpcschema.Input{Files: protoArgs.Files})
	protoResponse, err := http.Post("http://"+apiAddress+"/api/v1/recordings/import/proto", "application/json", strings.NewReader(string(protoBody)))
	if err != nil {
		t.Fatal(err)
	}
	var restProto operations.ProtoImportResult
	decodeErr := json.NewDecoder(protoResponse.Body).Decode(&restProto)
	_ = protoResponse.Body.Close()
	if decodeErr != nil || protoResponse.StatusCode != http.StatusOK || restProto.Created || restProto.Schema.ID != schemaID {
		t.Fatal("REST/MCP schema mismatch", restProto, protoResponse.StatusCode, decodeErr)
	}
	var schemaCount int
	if err := database.GetContext(ctx, &schemaCount, `SELECT count(*) FROM grpc_schemas WHERE id=$1`, schemaID); err != nil || schemaCount != 1 {
		t.Fatal("duplicate persisted schema", schemaCount, err)
	}
	// REST and HTTP MCP arbitrate the same durable request key.
	grpcArgs.RequestKey = uuid.NewString()
	grpcBody, _ := json.Marshal(grpcArgs)
	grpcResponse, err := http.Post("http://"+apiAddress+"/api/v1/grpc/replay", "application/json", strings.NewReader(string(grpcBody)))
	if err != nil {
		t.Fatal(err)
	}
	var restReplay operations.Operation
	decodeErr = json.NewDecoder(grpcResponse.Body).Decode(&restReplay)
	_ = grpcResponse.Body.Close()
	if decodeErr != nil || grpcResponse.StatusCode != http.StatusAccepted {
		t.Fatal(restReplay, grpcResponse.StatusCode, decodeErr)
	}
	assertUnaryReceipt(t, waitOperation(t, httpClient, restReplay.ID))
	httpAgain := output(t, call(t, httpClient, "replay_grpc", grpcArgs))
	if httpAgain["id"] != restReplay.ID || grpcRequests.Load() != 2 {
		t.Fatal("cross-transport duplicate", httpAgain, grpcRequests.Load())
	}
	operationResponse, err := http.Get("http://" + apiAddress + "/api/v1/operations/" + restReplay.ID)
	if err != nil {
		t.Fatal(err)
	}
	var restStatus map[string]any
	decodeErr = json.NewDecoder(operationResponse.Body).Decode(&restStatus)
	_ = operationResponse.Body.Close()
	if decodeErr != nil || operationResponse.StatusCode != http.StatusOK {
		t.Fatal(restStatus, decodeErr)
	}
	assertUnaryReceipt(t, restStatus)
	var persistedResult string
	if err := database.GetContext(ctx, &persistedResult, `SELECT result::text FROM operation_requests WHERE id=$1`, restReplay.ID); err != nil || strings.Contains(persistedResult, "LIVE_PRIVATE_") {
		t.Fatal("unsafe persisted replay result", err)
	}
	output(t, call(t, httpClient, "get_campaign_status", CampaignInput{CampaignID: id}))
	unauthenticated, err := http.Post(endpoint, "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	_ = unauthenticated.Body.Close()
	if unauthenticated.StatusCode != http.StatusUnauthorized {
		t.Fatal("HTTP authentication bypass", unauthenticated.StatusCode)
	}
	// Gin must flush notifications before the final MCP response too.
	httpStart := output(t, call(t, httpClient, "start_campaign", CampaignAction{CampaignID: id, RequestKey: uuid.NewString()}))
	waitOperation(t, httpClient, httpStart["id"].(string))
	assertLiveProgressCancellation(t, httpClient, progressUpdates, id)

	// A live observer must not consume the application's shutdown deadline.
	watchCtx, cancelWatch := context.WithTimeout(ctx, 10*time.Second)
	defer cancelWatch()
	watchDone := make(chan error, 1)
	go func() {
		_, err := httpClient.CallTool(watchCtx, &sdk.CallToolParams{Name: "watch_progress", Meta: sdk.Meta{"progressToken": "shutdown"}, Arguments: operations.ProgressInput{Kind: "campaign", ID: id, WaitSeconds: 30}})
		watchDone <- err
	}()
	// Wait for this observer, not a late notification from an earlier request.
	for nextProgress(t, progressUpdates).ProgressToken != "shutdown" {
	}
	// Isolate observer draining from net/http's grace period for unused connections.
	http.DefaultTransport.(*http.Transport).CloseIdleConnections()
	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	processDone := make(chan error, 1)
	go func() { processDone <- cmd.Wait() }()
	processWaited = true
	select {
	case err := <-processDone:
		if err != nil {
			t.Fatal("graceful shutdown failed", err)
		}
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		<-processDone //nolint:errcheck // killed process; only wait for cleanup
		// Preserve diagnostics for shutdown failures without relaxing its deadline.
		stderr, _ := os.ReadFile(log.Name())
		t.Fatalf("progress observer delayed HTTP shutdown; stderr: %s", stderr)
	}
	select {
	case <-watchDone: //nolint:errcheck // shutdown may end the observer with a transport error
	case <-time.After(time.Second):
		t.Fatal("observer survived application shutdown")
	}
	t.Log("live stdio/HTTP/REST unary replay and restart deduplication, progress cancellation, prompt shutdown, current migrations, engine, imports, findings, exports, reproduction and crawl acceptance passed")
}

// Cancellation ends the observation request, while the real campaign keeps running.
func assertLiveProgressCancellation(t *testing.T, c *sdk.ClientSession, updates <-chan sdk.ProgressNotificationParams, id string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.CallTool(ctx, &sdk.CallToolParams{Name: "watch_progress", Meta: sdk.Meta{"progressToken": uuid.NewString()}, Arguments: operations.ProgressInput{Kind: "campaign", ID: id, WaitSeconds: 30}})
		done <- err
	}()
	if p := nextProgress(t, updates); !strings.Contains(p.Message, "RUNNING") || p.Progress != 1 {
		t.Fatal("unexpected live progress", p)
	}
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("canceled observation succeeded")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("live observation did not cancel")
	}
	status := output(t, call(t, c, "get_campaign_status", CampaignInput{CampaignID: id}))
	if status["campaign"].(map[string]any)["status"] != "RUNNING" {
		t.Fatal("observation canceled the campaign", status)
	}
}
