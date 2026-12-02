package db

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/engine"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Exercise the accepted stop all the way to a running engine under a full evidence budget.
func TestLiveActiveCampaignStopsAtFullEvidenceQuota(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	logger := zerolog.Nop()
	entered := make(chan struct{})
	var first sync.Once
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { first.Do(func() { close(entered) }); w.WriteHeader(200) }))
	defer target.Close()
	rs := d.NewRecordingStore(logger)
	recording := model.RecordingSession{ID: uuid.NewString(), SchemaVersion: 1, CreatedAt: time.Now(), Kind: model.RecordingIndependent, Source: "json", Target: model.TargetInfo{Scheme: "http", Host: "stop.invalid", Port: 80, Path: "/"}, Entries: []model.Exchange{{RequestID: "seed", Request: model.RequestData{Method: "GET", Path: "/"}, Response: model.ResponseData{Status: 200}}}}
	if _, err := rs.Upsert(ctx, recording); err != nil {
		t.Fatal(err)
	}
	cs := NewCampaignStore(d.DB, logger)
	c := model.Campaign{ID: uuid.NewString(), Name: "quota stop", Status: model.CampaignCreated, CreatedAt: time.Now(), UpdatedAt: time.Now(), RecordingIDs: []string{recording.ID}, Config: model.CampaignConfig{Target: model.TargetURL{BaseURL: target.URL}, Limits: model.CampaignLimits{RPS: 10, ReqTimeoutMs: 1000}}}
	if err := cs.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	eng := engine.NewEngine(cs, d.NewFindingStore(logger), NewArtifactStore(d.DB, logger), corpus.NewManager(rs, logger), t.TempDir(), logger)
	service, err := operations.New(operations.Config{Campaigns: cs, Runner: eng, Ledger: NewOperationStore(d.DB)})
	if err != nil {
		t.Fatal(err)
	}
	var maxBytes, maxRows int64
	if err := d.DB.QueryRow(`SELECT max_bytes,max_rows FROM storage_budget WHERE id`).Scan(&maxBytes, &maxRows); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.DB.Exec(`UPDATE storage_budget SET max_bytes=$1,max_rows=$2 WHERE id`, maxBytes, maxRows)
		closing, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = service.Close(closing)
		_ = eng.StopAll(closing)
		_, _ = d.DB.Exec(`DELETE FROM operation_requests WHERE resource_id=$1`, c.ID)
		_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, c.ID)
		_, _ = d.DB.Exec(`DELETE FROM recordings WHERE id=$1`, recording.ID)
	})
	if err := eng.StartCampaign(ctx, &c); err != nil {
		t.Fatal(err)
	}
	// Legacy worker defaults are resolved consistently for startup comparison and retained history.
	runs, err := cs.ListRuns(ctx, c.ID, 1, 0)
	if err != nil || len(runs) != 1 {
		t.Fatal(runs, err)
	}
	var retainedWorkers int
	if err := d.DB.Get(&retainedWorkers, `SELECT (config->'limits'->>'workers')::int FROM campaign_runs WHERE id=$1`, runs[0].ID); err != nil || retainedWorkers != 4 {
		t.Fatal("effective worker count was not retained", retainedWorkers, err)
	}
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("campaign did not start")
	}
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=GREATEST(used_bytes,1),max_rows=GREATEST(used_rows,1) WHERE id`); err != nil {
		t.Fatal(err)
	}
	receipt, err := service.SubmitCampaignStop(ctx, operations.CampaignAction{CampaignID: c.ID, RequestKey: uuid.NewString()})
	if err != nil {
		t.Fatal("stop receipt rejected by evidence quota", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		o, err := service.Operation(ctx, receipt.ID)
		if err != nil {
			t.Fatal(err)
		}
		if o.State().Terminal() {
			if o.Status != "COMPLETED" {
				t.Fatal(o)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("stop receipt did not settle", o)
		}
		time.Sleep(5 * time.Millisecond)
	}
	for eng.IsRunning(c.ID) {
		if time.Now().After(deadline) {
			t.Fatal("campaign ignored accepted stop")
		}
		time.Sleep(5 * time.Millisecond)
	}
	saved, err := cs.GetByID(ctx, c.ID)
	if err != nil || saved.Status != model.CampaignStopped {
		t.Fatal(saved, err)
	}
}
