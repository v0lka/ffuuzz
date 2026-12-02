package db

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Quota rejection rolls back the entire archive, while deletion frees its accounted bytes.
func TestLiveRetainedInputsQuotaRollbackBoundsAndExpiration(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	store := NewCampaignStore(d.DB, zerolog.Nop())
	c := model.Campaign{ID: uuid.NewString(), Name: "retained quota", Status: model.CampaignCreated, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(), Config: model.CampaignConfig{Reproducibility: model.RunInputRetention{RetainInputs: true}}}
	if err := store.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec("DELETE FROM campaigns WHERE id=$1", c.ID) })
	run := model.CampaignRun{ID: uuid.NewString(), CampaignID: c.ID, CreatedAt: time.Now().UTC(), Seed: 9007199254740993, ConfigVersion: 1, AlgorithmVersion: model.CampaignRunAlgorithmVersion, Config: c.Config, RecordingIDs: []string{}}
	if err := store.BeginRun(ctx, &c, run); err != nil {
		t.Fatal(err)
	}
	source := corpus.MemorySource{Sessions: []model.RecordingSession{{ID: uuid.NewString(), Entries: []model.Exchange{{RequestID: uuid.NewString(), Request: model.RequestData{Method: "GET", Path: "/synthetic-private"}}}}}}
	visit := func(consume func(model.RecordingSession) error) error { return consume(source.Sessions[0]) }
	var maxBytes, used int64
	if err := d.DB.QueryRow(`SELECT max_bytes,used_bytes FROM storage_budget WHERE id`).Scan(&maxBytes, &used); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`UPDATE storage_budget SET max_bytes=$1 WHERE id`, maxBytes) })
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=used_bytes WHERE id`); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveRunInputs(ctx, run.ID, source.Digest(), nil, visit); !errors.Is(err, model.ErrStorageLimit) {
		t.Fatal("full quota accepted archive", err)
	}
	var count int
	if err := d.DB.Get(&count, `SELECT count(*) FROM campaign_run_inputs WHERE run_id=$1`, run.ID); err != nil || count != 0 {
		t.Fatal("partial archive committed", count, err)
	}
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=$1 WHERE id`, maxBytes); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveRunInputs(ctx, run.ID, source.Digest(), nil, visit); err != nil {
		t.Fatal(err)
	}
	// Retrying committed preparation preserves the same identity and expiration.
	if err := store.SaveRunInputs(ctx, run.ID, source.Digest(), nil, visit); err != nil {
		t.Fatal(err)
	}
	if err := store.CompleteRun(ctx, run.ID, model.CampaignFinished, model.ExecutionStats{}, "COMPLETED"); err != nil {
		t.Fatal(err)
	}
	limits := model.DefaultStorageLimits()
	limits.CorpusBytes = 1
	visited := false
	if _, err := store.ReadRunInputs(ctx, c.ID, run.ID, limits, func(model.RecordingSession) error { visited = true; return nil }); !errors.Is(err, model.ErrStorageLimit) || visited {
		t.Fatal("payload loaded before bounds check", visited, err)
	}
	if _, err := store.ReadRunInputs(ctx, uuid.NewString(), run.ID, model.DefaultStorageLimits(), nil); !errors.Is(err, model.ErrRunInputsUnavailable) {
		t.Fatal("cross-campaign inputs readable", err)
	}
	if _, err := d.DB.Exec(`UPDATE campaign_run_inputs SET expires_at=expires_at+interval '1 hour' WHERE run_id=$1`, run.ID); err == nil {
		t.Fatal("retention silently extended")
	}
	var before, after, archiveBytes int64
	if err := d.DB.Get(&before, `SELECT used_bytes FROM storage_budget WHERE id`); err != nil {
		t.Fatal(err)
	}
	if err := d.DB.Get(&archiveBytes, `SELECT ffuuzz_payload_size(to_jsonb(i))+(SELECT sum(ffuuzz_payload_size(to_jsonb(s))) FROM campaign_run_input_sessions s WHERE s.run_id=i.run_id) FROM campaign_run_inputs i WHERE i.run_id=$1`, run.ID); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteRunInputs(ctx, c.ID, run.ID); err != nil {
		t.Fatal(err)
	}
	if err := d.DB.Get(&after, `SELECT used_bytes FROM storage_budget WHERE id`); err != nil || before-after != archiveBytes {
		t.Fatal("deleted inputs did not release exact quota", before, after, archiveBytes, err)
	}
	// Insert an expired fixture directly; production writers never modify its TTL.
	if _, err := d.DB.Exec(`INSERT INTO campaign_run_inputs(run_id,version,expires_at,corpus_sha256,plan) VALUES($1,1,now()-interval '1 second',$2,'null')`, run.ID, source.Digest()); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(source.Sessions[0])
	if _, err := d.DB.Exec(`INSERT INTO campaign_run_input_sessions(run_id,ordinal,payload) VALUES($1,0,$2)`, run.ID, data); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ReadRunInputs(ctx, c.ID, run.ID, model.DefaultStorageLimits(), nil); !errors.Is(err, model.ErrRunInputsUnavailable) {
		t.Fatal("expired inputs remained usable", err)
	}
	if history, err := store.GetRun(ctx, c.ID, run.ID); err != nil || history.InputsRetained {
		t.Fatal("expired inputs advertised as available", history, err)
	}
	if err := store.PurgeExpiredRunInputs(ctx); err != nil {
		t.Fatal(err)
	}
	if err := d.DB.Get(&count, `SELECT count(*) FROM campaign_run_input_sessions WHERE run_id=$1`, run.ID); err != nil || count != 0 {
		t.Fatal("expiration retained private bytes", count, err)
	}
}
