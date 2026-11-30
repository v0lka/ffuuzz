package db

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

// New model/run tables obey existing quotas, campaign ownership and rollback rules.
func TestLiveMLTriageQuotaAssociationsAndMigration(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	s := NewMLTriageStore(d.DB)
	cid, other := uuid.NewString(), uuid.NewString()
	for _, id := range []string{cid, other} {
		if _, err := d.DB.Exec(`INSERT INTO campaigns(id,name)VALUES($1,'triage storage')`, id); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = d.DB.Exec(`UPDATE storage_budget SET max_bytes=1073741824,max_rows=1000000 WHERE id`)
		_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id IN($1,$2)`, cid, other)
	})
	makeModel := func(seed int64) model.MLTriageStoredModel {
		cfg := ml.DefaultTriageTrainConfig()
		cfg.Seed = seed
		m, err := ml.TrainTriage(ctx, nil, cfg)
		if err != nil {
			t.Fatal(err)
		}
		data, err := ml.MarshalTriageModel(m)
		if err != nil {
			t.Fatal(err)
		}
		return model.MLTriageStoredModel{Record: model.MLTriageModelRecord{ID: uuid.NewString(), CampaignID: cid, CreatedAt: time.Now().UTC(), ModelDigest: m.Summary.ModelDigest, TrainingCampaignIDs: []string{cid}, Summary: ml.TriageSummary(m)}, ModelJSON: data, SamplesJSON: []byte("[]")}
	}
	modelA := makeModel(42)
	saved, err := s.SaveTriageModel(ctx, modelA)
	if err != nil {
		t.Fatal(err)
	}
	assertBatchQuota(t, d)
	r := model.MLTriageRun{ID: uuid.NewString(), CampaignID: cid, ModelID: saved.ID, CreatedAt: time.Now().UTC(), InputSHA256: strings.Repeat("a", 64), Advisory: true, Status: "insufficient_data"}
	if _, err = s.SaveTriageRun(ctx, r, []model.MLTriageRunItem{}); err != nil {
		t.Fatal(err)
	}
	assertBatchQuota(t, d)
	bad := r
	bad.ID = uuid.NewString()
	bad.CampaignID = other
	if _, err = s.SaveTriageRun(ctx, bad, []model.MLTriageRunItem{}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("foreign model persisted", err)
	}
	oversized := makeModel(43)
	oversized.ModelJSON = []byte(strings.Repeat(" ", 2<<20) + "{}")
	if _, err = s.SaveTriageModel(ctx, oversized); err == nil {
		t.Fatal("oversized model persisted")
	}
	assertBatchQuota(t, d)
	if _, err = d.DB.Exec(`UPDATE storage_budget SET max_bytes=used_bytes,max_rows=used_rows WHERE id`); err != nil {
		t.Fatal(err)
	}
	if _, err = s.SaveTriageModel(ctx, makeModel(43)); err == nil {
		t.Fatal("quota was bypassed")
	}
	// Idempotent receipts stay readable and consume no additional quota at capacity.
	copy := modelA
	copy.Record.ID = uuid.NewString()
	again, err := s.SaveTriageModel(ctx, copy)
	if err != nil || again.ID != saved.ID {
		t.Fatal(again, err)
	}
	r.ID = uuid.NewString()
	againRun, err := s.SaveTriageRun(ctx, r, []model.MLTriageRunItem{})
	if err != nil || againRun.ID == r.ID {
		t.Fatal(againRun, err)
	}
	assertBatchQuota(t, d)
	if _, err = d.DB.Exec(`UPDATE storage_budget SET max_bytes=1073741824,max_rows=1000000 WHERE id`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"026_ml_triage.down.sql", "026_ml_triage.up.sql"} {
		b, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = d.DB.Exec(string(b)); err != nil {
			t.Fatal(err)
		}
		assertBatchQuota(t, d)
	}
}
