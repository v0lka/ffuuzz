package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
)

// Exercise actual proxy recording, large REST imports and retained run preparation together.
func TestLiveBuiltProductCombinedLoad(t *testing.T) {
	dsn, binary := os.Getenv("FFUUZZ_PRODUCT_TEST_DSN"), os.Getenv("FFUUZZ_SMOKE_BINARY")
	if dsn == "" || binary == "" {
		if os.Getenv("FFUUZZ_REQUIRE_PRODUCT_TESTS") == "1" {
			t.Fatal("product acceptance configuration required")
		}
		t.Skip("dedicated PostgreSQL and built binary required")
	}
	if err := validateProductTestDSN(dsn); err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(binary) {
		t.Fatal("absolute binary path required")
	}
	database := productDatabase(t, dsn)
	var captured, replayed atomic.Int64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.URL.Path == "/captured" {
			captured.Add(1)
		} else {
			replayed.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"synthetic":true}`)
	}))
	t.Cleanup(target.Close)
	targetURL, _ := url.Parse(target.URL)
	port, _ := strconv.Atoi(targetURL.Port())
	seed := productLoadSeed(port)
	var campaign string
	// Child processes and load workers stop before these synthetic rows are removed.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, query := range []string{
			`DELETE FROM operation_requests WHERE resource_id=$1`,
			`DELETE FROM findings WHERE campaign_id=$1`,
			`DELETE FROM campaigns WHERE id=$1`,
		} {
			if campaign != "" {
				if _, err := database.ExecContext(ctx, query, campaign); err != nil {
					t.Error("clean load campaign", err)
				}
			}
		}
		if _, err := database.ExecContext(ctx, `DELETE FROM recordings WHERE target_host='127.0.0.1' AND target_port=$1`, port); err != nil {
			t.Error("clean load recordings", err)
		}
	})
	p := startProduct(t, binary, dsn, t.TempDir())
	p.mustRequest(t, http.MethodPost, "/api/v1/recordings/import", map[string]any{"sessions": []model.RecordingSession{seed}}, http.StatusCreated, nil)
	config := model.CampaignConfig{
		Target: model.TargetURL{BaseURL: target.URL}, Reproducibility: model.RunInputRetention{RetainInputs: true},
		Limits: model.CampaignLimits{Workers: 2, RPS: 100, MaxTests: 100000, DurationSec: 30, ReqTimeoutMs: 1000},
	}
	created := p.mustCreateCampaign(t, map[string]any{"name": "combined load acceptance", "recording_ids": []string{seed.ID}, "config": config})
	campaign = created.ID

	// Bound every background call, and drain accepted requests before canceling their contexts.
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	stop, failures := make(chan struct{}), make(chan error, 1)
	var workers sync.WaitGroup
	var stopOnce sync.Once
	var proxyRequests, imports, reads atomic.Int64
	launch := func(work func(context.Context) error) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for {
				select {
				case <-stop:
					return
				case <-ctx.Done():
					return
				default:
				}
				if err := work(ctx); err != nil {
					select {
					case failures <- err:
					default:
					}
					return
				}
				select {
				case <-stop:
					return
				case <-ctx.Done():
					return
				case <-time.After(20 * time.Millisecond):
				}
			}
		}()
	}
	stopLoad := func() {
		stopOnce.Do(func() { close(stop) })
		workers.Wait()
	}
	t.Cleanup(stopLoad)
	checkLoad := func() {
		t.Helper()
		select {
		case err := <-failures:
			t.Fatal("combined load failed", err)
		default:
		}
		if err := ctx.Err(); err != nil {
			t.Fatal("combined load exceeded its deadline", err)
		}
	}

	// Four clients traverse the real proxy; their acknowledgements are reconciled with SQL below.
	proxyURL, _ := url.Parse(p.proxy)
	transport := &http.Transport{Proxy: http.ProxyURL(proxyURL)}
	defer transport.CloseIdleConnections()
	proxyClient := &http.Client{Transport: transport, Timeout: 5 * time.Second}
	for range 4 {
		launch(func(ctx context.Context) error {
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, target.URL+"/captured", strings.NewReader(strings.Repeat("synthetic", 512)))
			if err != nil {
				return err
			}
			r, err := proxyClient.Do(req)
			if err != nil {
				return err
			}
			_, readErr := io.Copy(io.Discard, r.Body)
			closeErr := r.Body.Close()
			if r.StatusCode != http.StatusOK {
				return fmt.Errorf("proxy returned %d", r.StatusCode)
			}
			if err := errors.Join(readErr, closeErr); err != nil {
				return err
			}
			proxyRequests.Add(1)
			return nil
		})
	}
	// Each unique 8 MiB import is retried with the same ID and must not append another copy.
	launch(func(ctx context.Context) error {
		input := seed
		input.ID = uuid.NewString()
		for attempt := range 2 {
			r, err := p.request(ctx, http.MethodPost, "/api/v1/recordings/import", map[string]any{"sessions": []model.RecordingSession{input}}, "")
			var result operations.ImportResult
			if err != nil || r.status != http.StatusCreated || json.Unmarshal(r.body, &result) != nil {
				return fmt.Errorf("load import failed: status=%d, error=%v", r.status, err)
			}
			if result.Failed != 0 || result.Imported != 1-attempt || result.Skipped != attempt {
				return fmt.Errorf("load import retry changed the result: %+v", result)
			}
		}
		imports.Add(1)
		return nil
	})
	// Poll normal read paths concurrently with command admission and finalization.
	launch(func(ctx context.Context) error {
		for _, path := range []string{"/healthz", "/api/v1/campaigns/" + campaign, "/api/v1/recordings/tree/page?limit=10"} {
			r, err := p.request(ctx, http.MethodGet, path, nil, "")
			if err != nil || r.status != http.StatusOK {
				return fmt.Errorf("load observation failed: status=%d, error=%v", r.status, err)
			}
		}
		reads.Add(1)
		return nil
	})
	productEventually(t, func() bool { checkLoad(); return imports.Load() > 0 && proxyRequests.Load() >= 4 && reads.Load() > 0 })

	// Repeated commands produce one receipt and one run, while all background writers remain active.
	var maxStart, maxStop time.Duration
	for cycle := range 4 {
		key := uuid.NewString()
		start := time.Now()
		o, err := p.command(ctx, campaign, "start", key)
		maxStart = max(maxStart, time.Since(start))
		if err != nil {
			t.Fatal(err)
		}
		again, err := p.command(ctx, campaign, "start", key)
		if err != nil || again.ID != o.ID {
			t.Fatal("start retry duplicated work", err)
		}
		if done := productOperation(t, p, o.ID); done.Status != "COMPLETED" {
			t.Fatal("start did not complete under load", done)
		}
		productCampaign(t, p, campaign, model.CampaignRunning)
		if cycle == 3 {
			break // Leave this final run active for the graceful process shutdown check.
		}
		key, start = uuid.NewString(), time.Now()
		o, err = p.command(ctx, campaign, "stop", key)
		maxStop = max(maxStop, time.Since(start))
		if err != nil {
			t.Fatal(err)
		}
		again, err = p.command(ctx, campaign, "stop", key)
		if err != nil || again.ID != o.ID {
			t.Fatal("stop retry duplicated work", err)
		}
		if done := productOperation(t, p, o.ID); done.Status != "COMPLETED" {
			t.Fatal("stop did not complete under load", done)
		}
		productCampaign(t, p, campaign, model.CampaignStopped)
		checkLoad()
	}
	stopLoad()
	checkLoad()
	if imports.Load() < 2 || replayed.Load() == 0 {
		t.Fatal("load did not overlap real imports and replay", imports.Load(), replayed.Load())
	}
	var capture model.CaptureStatus
	productEventually(t, func() bool {
		p.mustRequest(t, http.MethodGet, "/api/v1/recordings/capture-status", nil, http.StatusOK, &capture)
		return capture.InFlight == 0 && capture.Attempted == proxyRequests.Load()
	})
	if capture.Failed != 0 || capture.Saved != proxyRequests.Load() || captured.Load() != proxyRequests.Load() {
		t.Fatal("capture acknowledgements were lost under load", capture, proxyRequests.Load(), captured.Load())
	}
	// Shutdown must finalize the active run before PostgreSQL ownership and pools are released.
	p.stop(t)
	var runs, archives, exchanges int64
	if err := database.QueryRow(`SELECT count(*) FROM campaign_runs WHERE campaign_id=$1 AND status='STOPPED' AND completion_reason<>'' AND finished_at IS NOT NULL`, campaign).Scan(&runs); err != nil || runs != 4 {
		t.Fatal("shutdown lost run history or final state", runs, err)
	}
	if err := database.QueryRow(`SELECT count(*) FROM campaign_run_inputs i JOIN campaign_runs r ON r.id=i.run_id WHERE r.campaign_id=$1`, campaign).Scan(&archives); err != nil || archives != 4 {
		t.Fatal("retained inputs missing after shutdown", archives, err)
	}
	if err := database.QueryRow(`SELECT count(*) FROM exchanges e JOIN recordings r ON r.id=e.recording_id WHERE r.target_host='127.0.0.1' AND r.target_port=$1 AND r.source='proxy'`, port).Scan(&exchanges); err != nil || exchanges != proxyRequests.Load() {
		t.Fatal("saved capture count differs from SQL evidence", exchanges, err)
	}
	assertProductLoadQuota(t, database)
	t.Logf("combined load: proxy=%d, imports=%d x 8 MiB with retries, read cycles=%d, replay=%d, retained runs=%d, capture failures=%d; start accept max=%s, stop accept max=%s", proxyRequests.Load(), imports.Load(), reads.Load(), replayed.Load(), runs, capture.Failed, maxStart, maxStop)
}

// Only synthetic loopback traffic is generated, and one recording stays below the REST import cap.
func productLoadSeed(port int) model.RecordingSession {
	now := time.Now().UTC()
	seed := model.RecordingSession{
		ID: uuid.NewString(), Kind: model.RecordingIndependent, Source: "json", SchemaVersion: 1, CreatedAt: now,
		Target:  model.TargetInfo{Scheme: "http", Host: "127.0.0.1", Port: port, Path: "/seed"},
		Entries: make([]model.Exchange, 128),
	}
	for i := range seed.Entries {
		seed.Entries[i] = model.Exchange{
			RequestID: fmt.Sprint(i), StartedAt: now, DurationMs: 1,
			Request:  model.RequestData{Method: "POST", Path: "/seed", BodyB64: strings.Repeat("c3ludGhldGlj", 5500)},
			Response: model.ResponseData{Status: 200},
		}
	}
	return seed
}

// Recompute retained bytes and rows after every writer and runtime finalizer has drained.
func assertProductLoadQuota(t *testing.T, database *sql.DB) {
	t.Helper()
	_, err := database.Exec(`DO $$
DECLARE tbl TEXT; bytes BIGINT:=0; rows BIGINT:=0; b BIGINT; n BIGINT; expected_bytes BIGINT; expected_rows BIGINT;
BEGIN
 FOR tbl IN SELECT c.relname FROM pg_class c JOIN pg_namespace ns ON ns.oid=c.relnamespace
  WHERE ns.nspname=current_schema() AND c.relkind IN ('r','p') AND NOT c.relispartition
   AND EXISTS(SELECT 1 FROM pg_trigger t WHERE t.tgrelid=c.oid AND t.tgname='storage_budget_insert') LOOP
  EXECUTE format('SELECT COALESCE(sum(ffuuzz_payload_size(to_jsonb(r))),0),count(*) FROM %I r',tbl) INTO b,n;
  bytes:=bytes+b; rows:=rows+n;
 END LOOP;
 SELECT s.used_bytes+c.used_bytes,s.used_rows+c.used_rows INTO expected_bytes,expected_rows FROM storage_budget s CROSS JOIN control_budget c;
 IF bytes<>expected_bytes OR rows<>expected_rows THEN RAISE EXCEPTION 'load quota drift'; END IF;
END $$`)
	if err != nil {
		t.Fatal("quota accounting changed under concurrent load", err)
	}
}
