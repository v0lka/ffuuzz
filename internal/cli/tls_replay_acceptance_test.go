package cli

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// Verify startup policy through the finished binary, primary replay and queued reproduction.
func TestLiveBuiltProductTLSReplay(t *testing.T) {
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
	var campaigns, recordings, receipts []string
	t.Cleanup(func() {
		// Each subtest has already drained its runtime before removing private fixtures.
		for _, cleanup := range []struct {
			query string
			ids   []string
		}{
			{`DELETE FROM operation_requests WHERE resource_id=ANY($1::text[])`, campaigns},
			{`DELETE FROM findings WHERE campaign_id=ANY($1::uuid[])`, campaigns},
			{`DELETE FROM campaigns WHERE id=ANY($1::uuid[])`, campaigns},
			{`DELETE FROM recordings WHERE id=ANY($1::uuid[])`, recordings},
		} {
			if _, err := database.Exec(cleanup.query, pq.Array(cleanup.ids)); err != nil {
				t.Error("clean TLS acceptance fixture", err)
			}
		}
	})
	for _, skip := range []bool{false, true} {
		t.Run(map[bool]string{false: "verify", true: "explicit_opt_out"}[skip], func(t *testing.T) {
			var hits atomic.Int64
			target := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				hits.Add(1)
				if r.URL.Query().Get("q") != "seed" {
					w.WriteHeader(http.StatusInternalServerError)
				}
				_, _ = fmt.Fprint(w, "TLS acceptance response")
			}))
			defer target.Close()
			u, err := url.Parse(target.URL)
			if err != nil {
				t.Fatal(err)
			}
			port, err := strconv.Atoi(u.Port())
			if err != nil {
				t.Fatal(err)
			}
			p := startProduct(t, binary, dsn, t.TempDir(), "FFUUZZ_TLS_SKIP_VERIFY="+strconv.FormatBool(skip))
			defer p.stop(t)
			seedID := uuid.NewString()
			recordings = append(recordings, seedID)
			seed := model.RecordingSession{ID: seedID, Kind: model.RecordingIndependent, SchemaVersion: 1, CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "https", Host: u.Hostname(), Port: port, Path: "/tls"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now().UTC(), Request: model.RequestData{Method: "GET", Path: "/tls", Query: "q=seed"}, Response: model.ResponseData{Status: 200}}}}
			p.mustRequest(t, http.MethodPost, "/api/v1/recordings/import", map[string]any{"sessions": []model.RecordingSession{seed}}, http.StatusCreated, nil)
			config := model.CampaignConfig{Target: model.TargetURL{BaseURL: target.URL}, Limits: model.CampaignLimits{Workers: 1, RPS: 100, MaxTests: 1, ReqTimeoutMs: 1000}, Mutations: model.MutationConfig{Params: true, Param: []string{"remove"}, Intensity: 1}, Anomaly: model.AnomalyConfig{Detect5xx: true}, Triage: model.TriageConfig{ConfirmRuns: 1}}
			campaign := p.mustCreateCampaign(t, map[string]any{"name": "TLS acceptance", "recording_ids": []string{seedID}, "config": config})
			campaigns = append(campaigns, campaign.ID)
			op, err := p.command(context.Background(), campaign.ID, "start", uuid.NewString())
			if err != nil {
				t.Fatal(err)
			}
			receipts = append(receipts, op.ID)
			if done := productOperation(t, p, op.ID); done.Status != "COMPLETED" {
				t.Fatal("TLS campaign preparation failed", done)
			}
			finished := productCampaign(t, p, campaign.ID, model.CampaignFinished)
			if !skip {
				if hits.Load() != 0 || finished.Execution.RequestErrors != 1 || finished.Execution.RequestsSent != 0 {
					t.Fatal("default replay accepted an untrusted certificate", hits.Load(), finished)
				}
				return
			}
			var findings []model.Finding
			p.mustRequest(t, http.MethodGet, "/api/v1/campaigns/"+campaign.ID+"/findings", nil, http.StatusOK, &findings)
			if len(findings) != 1 || findings[0].Status != model.FindingConfirmed || hits.Load() < 4 {
				t.Fatal("TLS policy was lost during candidate/control confirmation", findings, hits.Load())
			}
			before := hits.Load()
			path := "/api/v1/findings/" + findings[0].ID
			p.mustRequest(t, http.MethodPost, path+"/reproduce", map[string]int{"runs": 1}, http.StatusAccepted, nil)
			var finding model.Finding
			productEventually(t, func() bool {
				p.mustRequest(t, http.MethodGet, path, nil, http.StatusOK, &finding)
				return model.ReproduceStatus(finding.ReproduceStatus).Terminal()
			})
			if finding.ReproduceStatus != string(model.ReproduceConfirmed) || hits.Load() <= before {
				t.Fatal("TLS policy was lost during queued reproduction", finding.ReproduceStatus, finding.ReproduceResult)
			}
		})
	}
}
