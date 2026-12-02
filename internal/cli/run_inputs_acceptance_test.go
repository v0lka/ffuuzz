package cli

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
)

// The shipped executable restores retained inputs across a complete process restart.
func TestLiveBuiltProductRetainedRunInputs(t *testing.T) {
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
	dir := t.TempDir()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	defer target.Close()
	seedID := uuid.NewString()
	var campaign string
	t.Cleanup(func() {
		_, _ = database.Exec(`DELETE FROM operation_requests WHERE resource_id=$1`, campaign)
		_, _ = database.Exec(`DELETE FROM findings WHERE campaign_id=$1`, campaign)
		_, _ = database.Exec(`DELETE FROM campaigns WHERE id=$1`, campaign)
		_, _ = database.Exec(`DELETE FROM recordings WHERE id=$1`, seedID)
	})
	p := startProduct(t, binary, dsn, dir)
	seed := model.RecordingSession{ID: seedID, Kind: model.RecordingIndependent, SchemaVersion: 1, CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Host: "retained.invalid", Port: 80, Path: "/private"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now().UTC(), Request: model.RequestData{Method: "GET", Path: "/private", Headers: map[string][]string{"Cookie": {"session=RETAINED_PRIVATE_TOKEN"}}}, Response: model.ResponseData{Status: 200}}}}
	p.mustRequest(t, http.MethodPost, "/api/v1/recordings/import", map[string]any{"sessions": []model.RecordingSession{seed}}, http.StatusCreated, nil)
	config := model.CampaignConfig{Reproducibility: model.RunInputRetention{RetainInputs: true}, Target: model.TargetURL{BaseURL: target.URL}, Limits: model.CampaignLimits{Workers: 1, RPS: 1000, MaxTests: 2, ReqTimeoutMs: 1000}}
	created := p.mustCreateCampaign(t, map[string]any{"name": "retained product acceptance", "recording_ids": []string{seedID}, "config": config})
	campaign = created.ID
	o, err := p.command(context.Background(), campaign, "start", uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	if done := productOperation(t, p, o.ID); done.Status != "COMPLETED" {
		t.Fatal(done)
	}
	productCampaign(t, p, campaign, model.CampaignFinished)
	var runs []model.CampaignRun
	p.mustRequest(t, http.MethodGet, "/api/v1/campaigns/"+campaign+"/runs", nil, http.StatusOK, &runs)
	if len(runs) != 1 || !runs[0].InputsRetained {
		t.Fatal("archive absent", runs)
	}
	original := runs[0]
	p.stop(t)
	p = startProduct(t, binary, dsn, dir)
	// A repeated key denotes one accepted run even after its first response was lost.
	path := "/api/v1/campaigns/" + campaign + "/runs/" + original.ID + "/repeat"
	key := uuid.NewString()
	submit := func(key string) operations.Operation {
		r, err := p.request(context.Background(), http.MethodPost, path, nil, key)
		var operation operations.Operation
		if err != nil || r.status != http.StatusAccepted || json.Unmarshal(r.body, &operation) != nil {
			t.Fatal("repeat receipt rejected", r.status, err, string(r.body))
		}
		return operation
	}
	first, second := submit(key), submit(key)
	if first.ID != second.ID || first.ResourceID != campaign {
		t.Fatal("repeat key duplicated work", first, second)
	}
	if done := productOperation(t, p, first.ID); done.Status != "COMPLETED" {
		t.Fatal(done)
	}
	productCampaign(t, p, campaign, model.CampaignFinished)
	response := p.mustRequest(t, http.MethodGet, "/api/v1/campaigns/"+campaign+"/runs", nil, http.StatusOK, &runs)
	if len(runs) != 2 || runs[0].SourceRunID != original.ID || runs[0].Seed != original.Seed || runs[0].CorpusSHA256 != original.CorpusSHA256 || strings.Contains(string(response.body), "RETAINED_PRIVATE_TOKEN") {
		t.Fatal("repeat provenance or privacy failed", runs)
	}
	for range 2 {
		p.mustRequest(t, http.MethodDelete, "/api/v1/campaigns/"+campaign+"/runs/"+original.ID+"/inputs", nil, http.StatusNoContent, nil)
	}
	failed := submit(uuid.NewString())
	if done := productOperation(t, p, failed.ID); done.Status != "FAILED" || done.ErrorCode != "RUN_INPUTS_UNAVAILABLE" {
		t.Fatal("deleted inputs were repeated", done)
	}
	var kept model.CampaignRun
	p.mustRequest(t, http.MethodGet, "/api/v1/campaigns/"+campaign+"/runs/"+original.ID, nil, http.StatusOK, &kept)
	if kept.InputsRetained || kept.Seed != original.Seed {
		t.Fatal("removal erased run history", kept)
	}
	t.Log("retained inputs, repeat receipts, restart, history privacy and independent deletion passed")
}
