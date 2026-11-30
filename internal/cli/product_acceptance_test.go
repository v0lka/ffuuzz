package cli

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"

	"ffuuzz/internal/controlapi"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

func TestProductAcceptanceDatabaseGuard(t *testing.T) {
	for _, raw := range []string{
		"postgres://postgres@127.0.0.1:55441/ffuuzz_product_acceptance?sslmode=disable",
		"postgresql://postgres@127.0.0.1:55441/ffuuzz_product_acceptance?connect_timeout=2",
	} {
		if err := validateProductTestDSN(raw); err != nil {
			t.Fatal(err)
		}
	}
	for _, raw := range []string{
		"", "postgres://postgres@localhost:55441/ffuuzz_product_acceptance",
		"postgres://postgres@127.0.0.1:55441/ffuuzz",
		"postgres://postgres@127.0.0.1:55441/ffuuzz_product_acceptance?host=external.invalid",
		"postgres://postgres@127.0.0.1:55441/ffuuzz_product_acceptance?options=-csearch_path=public",
		"postgres://postgres@127.0.0.1:55441/ffuuzz_product_acceptance?sslmode=disable&sslmode=require",
	} {
		if validateProductTestDSN(raw) == nil {
			t.Error("unsafe acceptance database allowed")
		}
	}
}

func productOperation(t *testing.T, p *productProcess, id string) operations.Operation {
	t.Helper()
	var o operations.Operation
	productEventually(t, func() bool {
		p.mustRequest(t, http.MethodGet, "/api/v1/operations/"+id, nil, http.StatusOK, &o)
		return o.State().Terminal()
	})
	return o
}

func productCampaign(t *testing.T, p *productProcess, id string, status model.CampaignStatus) controlapi.CampaignView {
	t.Helper()
	var c controlapi.CampaignView
	productEventually(t, func() bool {
		p.mustRequest(t, http.MethodGet, "/api/v1/campaigns/"+id, nil, http.StatusOK, &c)
		return c.Status == status
	})
	return c
}

// Exercise the finished binary, its embedded assets and real PostgreSQL sessions.
func TestLiveBuiltProduct(t *testing.T) {
	dsn, binary := os.Getenv("FFUUZZ_PRODUCT_TEST_DSN"), os.Getenv("FFUUZZ_SMOKE_BINARY")
	if dsn == "" || binary == "" {
		if os.Getenv("FFUUZZ_REQUIRE_PRODUCT_TESTS") == "1" {
			t.Fatal("FFUUZZ_PRODUCT_TEST_DSN and FFUUZZ_SMOKE_BINARY are required")
		}
		t.Skip("dedicated PostgreSQL and an explicitly built FFUUZZ binary required")
	}
	if err := validateProductTestDSN(dsn); err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(binary) {
		t.Fatal("FFUUZZ_SMOKE_BINARY must be absolute")
	}
	database := productDatabase(t, dsn)
	ctx := context.Background()
	dir := t.TempDir()
	const secret = "PRODUCT_PRIVATE_AUTH_CANARY"
	var hits atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "session="+secret+"; HttpOnly")
		if r.URL.Query().Get("q") != "seed" {
			w.WriteHeader(http.StatusInternalServerError)
		}
		_, _ = fmt.Fprint(w, `{"message":"local acceptance response"}`)
	}))
	t.Cleanup(target.Close)
	targetURL, _ := url.Parse(target.URL)
	port, _ := strconv.Atoi(targetURL.Port())
	seedID := uuid.NewString()
	seed := model.RecordingSession{ID: seedID, SchemaVersion: 1, CreatedAt: time.Now().UTC(),
		Target: model.TargetInfo{Scheme: "http", Host: "127.0.0.1", Port: port, Path: "/smoke"},
		Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now().UTC(), DurationMs: 1,
			Request:  model.RequestData{Method: "GET", Path: "/smoke", Query: "q=seed", Headers: map[string][]string{"Authorization": {"Bearer " + secret}}},
			Response: model.ResponseData{Status: 200, Headers: map[string][]string{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"message":"seed"}`))}}}}
	var campaigns, receipts []string
	t.Cleanup(func() {
		// Registered before any process: all runtimes have stopped before cleanup.
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		// Interrupted preparation may not have assigned its resource_id yet.
		if _, err := database.ExecContext(cleanupCtx, "DELETE FROM operation_requests WHERE resource_id=ANY($1) OR id=ANY($2::uuid[])", pq.Array(campaigns), pq.Array(receipts)); err != nil {
			t.Errorf("clean command receipts: %v", err)
		}
		for _, query := range []string{"DELETE FROM history_artifact_deletions WHERE campaign_id=ANY($1)", "DELETE FROM findings WHERE campaign_id=ANY($1)", "DELETE FROM campaigns WHERE id=ANY($1)"} {
			if _, err := database.ExecContext(cleanupCtx, query, pq.Array(campaigns)); err != nil {
				t.Errorf("clean campaign fixture: %v", err)
			}
		}
		if _, err := database.ExecContext(cleanupCtx, "DELETE FROM recordings WHERE id=$1", seedID); err != nil {
			t.Errorf("clean recording fixture: %v", err)
		}
	})
	p := startProduct(t, binary, dsn, dir)
	productCorpusMatchesStorage(t, p, database)

	// The embedded entry point and referenced bundles must be served as real assets.
	page := p.mustRequest(t, http.MethodGet, "/ui/", nil, http.StatusOK, nil)
	if !strings.Contains(string(page.body), `id="root"`) {
		t.Fatal("embedded application root is missing")
	}
	assets := regexp.MustCompile(`(?:src|href)="(/ui/assets/[^"?#]+)"`).FindAllSubmatch(page.body, -1)
	if len(assets) == 0 {
		t.Fatal("embedded application has no referenced assets")
	}
	for _, asset := range assets {
		bundle := p.mustRequest(t, http.MethodGet, string(asset[1]), nil, http.StatusOK, nil)
		if len(bundle.body) == 0 || strings.Contains(bundle.header.Get("Content-Type"), "text/html") {
			t.Fatal("asset route returned an empty bundle or SPA fallback")
		}
	}
	// Missing bundles are strict 404s; dotted client routes still serve the SPA.
	for _, extension := range []string{"js", "css", "map"} {
		missing := p.mustRequest(t, http.MethodGet, "/ui/assets/review-missing."+extension, nil, http.StatusNotFound, nil)
		if strings.Contains(missing.header.Get("Content-Type"), "text/html") {
			t.Fatal("missing bundle returned SPA HTML")
		}
	}
	p.mustRequest(t, http.MethodGet, "/ui/campaigns/review.name", nil, http.StatusOK, nil)
	var imported operations.ImportResult
	p.mustRequest(t, http.MethodPost, "/api/v1/recordings/import", map[string]any{"sessions": []model.RecordingSession{seed}}, http.StatusCreated, &imported)
	// The shipped binary serves bounded previews while cURL reads the original request.
	var pageView operations.RecordingEntryPage
	p.mustRequest(t, http.MethodGet, "/api/v1/recordings/"+seedID+"/entries?limit=1&max_body_bytes=1", nil, http.StatusOK, &pageView)
	if pageView.RecordingID != seedID || len(pageView.Items) != 1 || pageView.NextOffset != nil || pageView.MaxBodyBytes != 1 {
		t.Fatal("invalid product recording page", pageView)
	}
	preview, err := base64.StdEncoding.DecodeString(pageView.Items[0].Response.BodyB64)
	if err != nil || string(preview) != "{" || !pageView.Items[0].Response.BodyTruncated {
		t.Fatal("product body preview ignored byte limit", err)
	}
	exported := p.mustRequest(t, http.MethodGet, "/api/v1/recordings/"+seedID+"/curl?exchange_index=0", nil, http.StatusOK, nil)
	if !strings.Contains(string(exported.body), "q=seed") {
		t.Fatal("product cURL lost the selected request")
	}

	if imported.Imported != 1 || imported.Failed != 0 || !slices.Equal(imported.SessionIDs, []string{seedID}) {
		t.Fatalf("seed import failed: %+v", imported)
	}
	productCorpusMatchesStorage(t, p, database)
	makeCampaign := func(maxTests int) string {
		config := model.CampaignConfig{Target: model.TargetURL{BaseURL: target.URL},
			Limits:    model.CampaignLimits{Workers: 2, RPS: 50, MaxTests: maxTests, ReqTimeoutMs: 1000},
			Mutations: model.MutationConfig{Params: true, Param: []string{"remove"}, Intensity: 1},
			Anomaly:   model.AnomalyConfig{Detect5xx: true}, Triage: model.TriageConfig{ConfirmRuns: 1}}
		c := p.mustCreateCampaign(t, map[string]any{"name": "product acceptance", "recording_ids": []string{seedID}, "config": config})
		campaigns = append(campaigns, c.ID)
		return c.ID
	}
	start := func(id, key string) operations.Operation {
		o, err := p.command(ctx, id, "start", key)
		if err != nil {
			t.Fatal(err)
		}
		receipts = append(receipts, o.ID)
		if done := productOperation(t, p, o.ID); done.Status != "COMPLETED" {
			t.Fatalf("start failed: %+v", done)
		}
		return o
	}
	id, key := makeCampaign(6), uuid.NewString()
	// A historical ambiguous selection must fail before network traffic, then permit explicit classification.
	if _, err := database.ExecContext(ctx, "UPDATE recordings SET kind='unclassified' WHERE id=$1", seedID); err != nil {
		t.Fatal(err)
	}
	ambiguous, err := p.command(ctx, id, "start", uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	receipts = append(receipts, ambiguous.ID)
	if done := productOperation(t, p, ambiguous.ID); done.Status != "FAILED" || done.ErrorCode != "RECORDING_KIND_REQUIRED" || hits.Load() != 0 {
		t.Fatal("unclassified recording issued target traffic", done, hits.Load())
	}
	var classified model.RecordingSession
	p.mustRequest(t, http.MethodPatch, "/api/v1/recordings/"+seedID+"/kind", operations.RecordingKindInput{Kind: model.RecordingIndependent}, http.StatusOK, &classified)
	if classified.Kind != model.RecordingIndependent || classified.Source != "json" {
		t.Fatal(classified)
	}
	var tree operations.RecordingTreePage
	p.mustRequest(t, http.MethodGet, "/api/v1/recordings/tree/page?limit=1&offset=0", nil, http.StatusOK, &tree)
	if tree.CountsScope != "page" || len(tree.Items) == 0 {
		t.Fatal(tree)
	}
	t.Log("embedded UI and seed import passed; exercising simultaneous start retries")
	// Parallel requests share one key and must produce one receipt and one run.
	type result struct {
		operation operations.Operation
		err       error
	}
	accepted := make(chan result, 8)
	for range 8 {
		go func() { o, err := p.command(ctx, id, "start", key); accepted <- result{o, err} }()
	}
	var receipt operations.Operation
	for range 8 {
		r := <-accepted
		if r.err != nil {
			t.Fatal(r.err)
		}
		receipts = append(receipts, r.operation.ID)
		if receipt.ID != "" && receipt.ID != r.operation.ID {
			t.Fatal("concurrent retries created different receipts")
		}
		receipt = r.operation
	}
	if done := productOperation(t, p, receipt.ID); done.Status != "COMPLETED" {
		t.Fatalf("start failed: %+v", done)
	}
	first := productCampaign(t, p, id, model.CampaignFinished)
	var runs []model.CampaignRun
	p.mustRequest(t, http.MethodGet, "/api/v1/campaigns/"+id+"/runs", nil, http.StatusOK, &runs)
	if len(runs) != 1 || runs[0].TestsDone != 6 || len(runs[0].CorpusSHA256) != 64 {
		t.Fatalf("run history is incomplete: %+v", runs)
	}
	firstRun := runs[0]
	var findings []model.Finding
	p.mustRequest(t, http.MethodGet, "/api/v1/campaigns/"+id+"/findings", nil, http.StatusOK, &findings)
	if len(findings) == 0 || findings[0].Type != model.FindingServerError {
		t.Fatal("deterministic 5xx finding was not published")
	}
	for _, path := range []string{"/api/v1/findings/" + findings[0].ID + "/evidence", "/api/v1/campaigns/" + id + "/report?format=json"} {
		r := p.mustRequest(t, http.MethodGet, path, nil, http.StatusOK, nil)
		if strings.Contains(string(r.body), secret) {
			t.Fatal("redacted product output exposed an authorization or cookie value")
		}
	}
	p.mustRequest(t, http.MethodGet, "/api/v1/findings/"+findings[0].ID+"/artifact", nil, http.StatusOK, nil)
	start(id, uuid.NewString())
	second := productCampaign(t, p, id, model.CampaignFinished)
	p.mustRequest(t, http.MethodGet, "/api/v1/campaigns/"+id+"/runs", nil, http.StatusOK, &runs)
	if len(runs) != 2 || first.ActiveRunID == second.ActiveRunID {
		t.Fatal("a new run replaced the previous history")
	}
	var retained model.CampaignRun
	p.mustRequest(t, http.MethodGet, "/api/v1/campaigns/"+id+"/runs/"+firstRun.ID, nil, http.StatusOK, &retained)
	if retained.TestsDone != firstRun.TestsDone || retained.Seed != firstRun.Seed || retained.CorpusSHA256 != firstRun.CorpusSHA256 {
		t.Fatal("the previous run's immutable input or result changed")
	}
	if retry := start(id, key); retry.ID != receipt.ID {
		t.Fatal("a completed retry accepted another start")
	}
	p.mustRequest(t, http.MethodGet, "/api/v1/campaigns/"+id+"/runs", nil, http.StatusOK, &runs)
	if len(runs) != 2 {
		t.Fatal("an old request key created an extra run")
	}

	// Stop a long run, then lose the owner session during its next execution.
	longID := makeCampaign(100000)
	start(longID, uuid.NewString())
	productCampaign(t, p, longID, model.CampaignRunning)
	stop, err := p.command(ctx, longID, "stop", uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	receipts = append(receipts, stop.ID)
	if done := productOperation(t, p, stop.ID); done.Status != "COMPLETED" {
		t.Fatalf("stop failed: %+v", done)
	}
	productCampaign(t, p, longID, model.CampaignStopped)
	start(longID, uuid.NewString())
	active := productCampaign(t, p, longID, model.CampaignRunning)
	var ownerPID int
	if err := database.QueryRow("SELECT backend_pid FROM runtime_owner WHERE id").Scan(&ownerPID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec("SELECT pg_terminate_backend($1)", ownerPID); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.done:
		if p.err == nil {
			t.Fatal("ownership loss was reported as successful completion")
		}
	case <-time.After(15 * time.Second):
		t.Fatal("runtime did not stop after losing its owner session")
	}
	p = startProduct(t, binary, dsn, dir)
	productCorpusMatchesStorage(t, p, database)
	productCampaign(t, p, longID, model.CampaignStopped)
	var recovered model.CampaignRun
	p.mustRequest(t, http.MethodGet, "/api/v1/campaigns/"+longID+"/runs/"+active.ActiveRunID, nil, http.StatusOK, &recovered)
	if recovered.CompletionReason != "PROCESS_INTERRUPTED" {
		t.Fatalf("restart concealed abnormal termination: %+v", recovered)
	}
	if retry := start(id, key); retry.ID != receipt.ID {
		t.Fatal("restart lost the completed command's identity")
	}
	t.Log("run history, evidence, stop and owner-loss recovery passed")

	// Block corpus preparation, kill the process, and retain an interrupted receipt.
	tx, err := database.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.Exec("LOCK TABLE recordings IN ACCESS EXCLUSIVE MODE"); err != nil {
		t.Fatal(err)
	}
	before := hits.Load()
	crashKey := uuid.NewString()
	pending, err := p.command(ctx, longID, "start", crashKey)
	if err != nil {
		t.Fatal(err)
	}
	receipts = append(receipts, pending.ID)
	productEventually(t, func() bool {
		var waiting bool
		if err := database.QueryRow(`SELECT EXISTS(SELECT 1 FROM pg_locks WHERE relation='recordings'::regclass AND NOT granted)`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	if err := p.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Fatal("crashed product did not exit")
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	p = startProduct(t, binary, dsn, dir)
	done := productOperation(t, p, pending.ID)
	if done.Status != "INTERRUPTED" || done.ErrorCode != "RESTARTED" {
		t.Fatalf("crashed preparation lost its receipt: %+v", done)
	}
	retry, err := p.command(ctx, longID, "start", crashKey)
	if err != nil || retry.ID != pending.ID || retry.Status != "INTERRUPTED" {
		t.Fatal("retry repeated uncertain preparation", retry, err)
	}
	if hits.Load() != before {
		t.Fatal("uncertain preparation sent target traffic after recovery")
	}
	t.Log("interrupted preparation retained its receipt without automatic reexecution")
	exerciseProductHistory(t, p, binary, dsn, dir, id, longID, firstRun.ID, findings[0].ID)
}
