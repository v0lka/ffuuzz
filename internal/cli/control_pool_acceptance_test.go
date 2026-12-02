package cli

import (
	"context"
	"encoding/base64"
	"encoding/json"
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
	"testing"
	"time"

	"ffuuzz/internal/controlapi"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Every data slot is blocked in PostgreSQL while real REST and MCP stop calls run.
func TestLiveBuiltProductStopWithExhaustedPool(t *testing.T) {
	dsn, binary := os.Getenv("FFUUZZ_PRODUCT_TEST_DSN"), os.Getenv("FFUUZZ_SMOKE_BINARY")
	if dsn == "" || binary == "" {
		if os.Getenv("FFUUZZ_REQUIRE_PRODUCT_TESTS") == "1" {
			t.Fatal("product acceptance configuration required")
		}
		t.Skip("dedicated PostgreSQL and built binary required")
	}
	if err := validateProductTestDSN(dsn); err != nil || !filepath.IsAbs(binary) {
		t.Fatal("dedicated local database and absolute binary path required", err)
	}
	for _, first := range []string{"REST", "MCP"} {
		t.Run(first, func(t *testing.T) {
			database := productDatabase(t, dsn)
			entered, canceled := make(chan struct{}), make(chan struct{})
			var enterOnce, cancelOnce sync.Once
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				enterOnce.Do(func() { close(entered) })
				<-r.Context().Done()
				cancelOnce.Do(func() { close(canceled) })
			}))
			t.Cleanup(target.Close)
			u, _ := url.Parse(target.URL)
			port, _ := strconv.Atoi(u.Port())
			now := time.Now().UTC()
			seed := model.RecordingSession{
				ID: uuid.NewString(), Kind: model.RecordingIndependent, Source: "json", SchemaVersion: 1, CreatedAt: now,
				Target: model.TargetInfo{Scheme: "http", Host: "127.0.0.1", Port: port, Path: "/stop-test"},
				Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: now, Request: model.RequestData{
					Method: "POST", Path: "/stop-test", BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"synthetic":true}`)),
				}, Response: model.ResponseData{Status: 200}}},
			}
			var campaign string
			// The process and blocked imports drain before fixture deletion begins.
			t.Cleanup(func() {
				for _, query := range []string{`DELETE FROM operation_requests WHERE resource_id=$1`, `DELETE FROM findings WHERE campaign_id=$1`, `DELETE FROM campaigns WHERE id=$1`} {
					if _, err := database.Exec(query, campaign); err != nil {
						t.Error("clean stop fixture", err)
					}
				}
				if _, err := database.Exec(`DELETE FROM recordings WHERE target_host='127.0.0.1' AND target_port=$1`, port); err != nil {
					t.Error("clean stop recordings", err)
				}
			})
			token := strings.Repeat("synthetic-control-token-", 2)
			p := startProduct(t, binary, dsn, t.TempDir(), "FFUUZZ_MCP_TOKEN="+token, "FFUUZZ_DB_MAX_OPEN_CONNS=4")
			p.mustRequest(t, http.MethodPost, "/api/v1/recordings/import", map[string]any{"sessions": []model.RecordingSession{seed}}, http.StatusCreated, nil)
			var created controlapi.CampaignView
			cfg := model.CampaignConfig{Target: model.TargetURL{BaseURL: target.URL}, Limits: model.CampaignLimits{Workers: 1, RPS: 10, MaxTests: 1000, ReqTimeoutMs: 30000}}
			created = p.mustCreateCampaign(t, map[string]any{"name": "stop under pool starvation", "recording_ids": []string{seed.ID}, "config": cfg})
			campaign = created.ID
			start, err := p.command(context.Background(), campaign, "start", uuid.NewString())
			if err != nil || productOperation(t, p, start.ID).Status != "COMPLETED" {
				t.Fatal("campaign did not start", err)
			}
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("campaign did not issue its HTTP request")
			}

			// SDK requests traverse the actual authenticated Streamable HTTP endpoint.
			transport := &http.Transport{Proxy: nil}
			t.Cleanup(transport.CloseIdleConnections)
			client := &http.Client{Transport: controlTokenTransport{base: transport, token: token}}
			mcpClient, err := sdk.NewClient(&sdk.Implementation{Name: "control-reserve-test", Version: "1"}, nil).Connect(context.Background(), &sdk.StreamableClientTransport{Endpoint: p.base + "/mcp", HTTPClient: client}, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = mcpClient.Close() })
			var runID string
			if err := database.QueryRow(`SELECT active_run_id FROM campaigns WHERE id=$1`, campaign).Scan(&runID); err != nil {
				t.Fatal(err)
			}
			locked, err := database.Begin()
			if err != nil {
				t.Fatal(err)
			}
			// Registered last: always unlock and join writers before stopping the child.
			importCtx, cancelImports := context.WithCancel(context.Background())
			var imports sync.WaitGroup
			results := make(chan error, 2)
			t.Cleanup(func() { _ = locked.Rollback(); cancelImports(); imports.Wait() })
			if _, err := locked.Exec(`SELECT id FROM storage_budget WHERE id FOR UPDATE`); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				input := seed
				input.ID = uuid.NewString()
				imports.Add(1)
				go func() {
					defer imports.Done()
					r, err := p.request(importCtx, http.MethodPost, "/api/v1/recordings/import", map[string]any{"sessions": []model.RecordingSession{input}}, "")
					if err == nil && r.status != http.StatusCreated {
						err = fmt.Errorf("blocked import returned %d", r.status)
					}
					results <- err
				}()
			}
			// Four connections retain two data slots and two reserved control slots.
			waitCtx, cancelWait := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancelWait()
			var blocked int
			for blocked < 2 && waitCtx.Err() == nil {
				if err := database.QueryRowContext(waitCtx, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%INSERT INTO recordings%'`).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				if blocked < 2 {
					time.Sleep(time.Millisecond)
				}
			}
			if blocked != 2 {
				t.Fatal("ordinary connections were not all blocked", blocked)
			}

			// Either transport accepts first; the other must retrieve the same receipt.
			key := uuid.NewString()
			stopCtx, cancelStop := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancelStop()
			call := func(protocol string) operations.Operation {
				t.Helper()
				if protocol == "REST" {
					// A run-bound Stop needs no new journal key under pool starvation.
					req, err := http.NewRequestWithContext(stopCtx, http.MethodPost, p.base+"/api/v1/campaigns/"+campaign+"/stop?run_id="+runID, nil)
					if err != nil {
						t.Fatal(err)
					}
					response, err := client.Do(req)
					if err != nil {
						t.Fatal("REST stop waited for ordinary capacity", err)
					}
					defer func() { _ = response.Body.Close() }()
					var o operations.Operation
					if err := json.NewDecoder(response.Body).Decode(&o); err != nil || response.StatusCode != http.StatusAccepted {
						t.Fatal("invalid keyless stop", response.StatusCode, err)
					}
					return o
				}
				r, err := mcpClient.CallTool(stopCtx, &sdk.CallToolParams{Name: "stop_campaign", Arguments: operations.CampaignAction{CampaignID: campaign, RunID: runID, RequestKey: key}})
				if err != nil || r.IsError {
					t.Fatal("MCP stop waited for ordinary capacity", r, err)
				}
				encoded, err := json.Marshal(r.StructuredContent)
				var out struct {
					Data operations.Operation `json:"data"`
				}
				if err != nil || json.Unmarshal(encoded, &out) != nil || out.Data.ID == "" {
					t.Fatal("invalid MCP stop receipt", err)
				}
				return out.Data
			}
			began := time.Now()
			command := call(first)
			other := "REST"
			if first == "REST" {
				other = "MCP"
			}
			if again := call(other); again.ID != command.ID {
				t.Fatal("cross-transport retry created a second stop receipt")
			}
			select {
			case <-canceled:
			case <-stopCtx.Done():
				t.Fatal("stop did not cancel the actual HTTP request before unlocking data")
			}
			cancelDelay := time.Since(began)
			var observed operations.Operation
			p.mustRequest(t, http.MethodGet, "/api/v1/operations/"+command.ID, nil, http.StatusOK, &observed)
			if observed.ID != command.ID {
				t.Fatal("stop receipt was not observable during pool starvation")
			}

			// Release storage only after cancellation; then verify durable finalization.
			if err := locked.Rollback(); err != nil {
				t.Fatal(err)
			}
			imports.Wait()
			for range 2 {
				if err := <-results; err != nil {
					t.Fatal("ordinary import did not resume", err)
				}
			}
			if done := productOperation(t, p, command.ID); done.Status != "COMPLETED" {
				t.Fatal("stop did not finalize after releasing data", done)
			}
			productCampaign(t, p, campaign, model.CampaignStopped)
			var receipts, runs int
			if err := database.QueryRow(`SELECT count(*) FROM run_controls WHERE resource_id=$1 AND kind='http' AND cancel_requested`, campaign).Scan(&receipts); err != nil || receipts != 1 {
				t.Fatal("stop receipt count changed", receipts, err)
			}
			if err := database.QueryRow(`SELECT count(*) FROM campaign_runs WHERE campaign_id=$1 AND status='STOPPED' AND finished_at IS NOT NULL AND completion_reason=$2`, campaign, model.RunUserStopped).Scan(&runs); err != nil || runs != 1 {
				t.Fatal("stop lost run finalization", runs, err)
			}
			assertProductLoadQuota(t, database)
			t.Logf("%s first: %d data sessions blocked; target canceled in %s before unlocking; one completed stop receipt and one stopped run", first, blocked, cancelDelay)
		})
	}
}

// Authorization belongs to the local test client and never changes shared requests.
type controlTokenTransport struct {
	base  http.RoundTripper
	token string
}

func (t controlTokenTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	copy := r.Clone(r.Context())
	copy.Header.Set("Authorization", "Bearer "+t.token)
	return t.base.RoundTrip(copy)
}
