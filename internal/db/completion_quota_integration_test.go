package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"
)

// Isolate quota mutations and migration roundtrips from other acceptance fixtures.
func completionQuotaDatabase(t *testing.T, versions ...uint) *Database {
	t.Helper()
	version := uint(38)
	if len(versions) > 0 {
		version = versions[0]
	}
	raw, err := sqlx.Connect("postgres", migrationFixture(t, version))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	return &Database{DB: raw}
}

func fillCompletionQuota(t *testing.T, d *Database) {
	t.Helper()
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=GREATEST(used_bytes,1),max_rows=GREATEST(used_rows,1) WHERE id`); err != nil {
		t.Fatal(err)
	}
}

func TestLiveCrawlCompletionAndRecoveryAtFullQuota(t *testing.T) {
	for _, recover := range []bool{false, true} {
		t.Run(map[bool]string{false: "completion", true: "recovery"}[recover], func(t *testing.T) {
			d := completionQuotaDatabase(t, 43)
			store := NewCrawlStore(d.DB)
			now := time.Now().UTC()
			job := model.CrawlJob{ID: uuid.NewString(), TargetURL: "https://crawl.test/", Mode: "http", Status: model.CrawlRunning, CreatedAt: now, UpdatedAt: now, RecordingIDs: []string{}}
			if err := store.Create(context.Background(), job); err != nil {
				t.Fatal(err)
			}
			capture := model.RecordingSession{ID: uuid.NewString(), SchemaVersion: 1, CreatedAt: now, Target: model.TargetInfo{Scheme: "https", Host: "crawl.test", Port: 443, Path: "/"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: now, Request: model.RequestData{Method: "GET", Path: "/"}}}}
			if _, err := NewRecordingStore(d.DB, zerolog.Nop()).AppendCrawlSession(context.Background(), job.ID, capture); err != nil {
				t.Fatal(err)
			}
			fillCompletionQuota(t, d)
			// Final counters, captured references and diagnostics must not need new evidence capacity.
			job.Stats.Requests = 10000
			job.RecordingIDs = []string{capture.ID}
			job.Messages = []string{"crawl stopped at capacity"}
			job.Partial = true
			if err := store.Update(context.Background(), job); err != nil {
				t.Fatal(err)
			}
			if recover {
				if err := store.RecoverInterrupted(context.Background()); err != nil {
					t.Fatal(err)
				}
			} else {
				job.Status = model.CrawlFinished
				job.CompletedAt = &now
				if err := store.Update(context.Background(), job); err != nil {
					t.Fatal(err)
				}
			}
			saved, err := store.GetByID(context.Background(), job.ID)
			if err != nil || saved.CompletedAt == nil || saved.Stats.Requests != 10000 || len(saved.RecordingIDs) != 1 {
				t.Fatalf("terminal state lost: %+v %v", saved, err)
			}
			if recover && saved.Status != model.CrawlFailed || !recover && saved.Status != model.CrawlFinished {
				t.Fatal(saved.Status)
			}
			assertBatchQuota(t, d)
			// User data and unknown snapshot fields retain the strict byte budget.
			saved.TargetURL += strings.Repeat("x", 512)
			if err := store.Update(context.Background(), *saved); !errors.Is(err, model.ErrStorageLimit) {
				t.Fatal("target growth bypassed quota", err)
			}
			if _, err := d.DB.Exec(`UPDATE crawl_jobs SET snapshot=snapshot || jsonb_build_object('unknown',repeat('x',512)) WHERE id=$1`, job.ID); err == nil {
				t.Fatal("unknown fields bypassed quota")
			}
			assertBatchQuota(t, d)
		})
	}
}

func TestLiveGRPCReproductionCompletionAtFullQuota(t *testing.T) {
	d := completionQuotaDatabase(t)
	store := NewGRPCHistoryStore(d.DB)
	finding := model.GRPCFinding{ID: uuid.NewString(), CampaignID: uuid.NewString(), SchemaID: uuid.NewString(), Method: "/quota.Service/Call", CreatedAt: time.Now().UTC(), Confirmed: true}
	parent := model.GRPCObject{ID: finding.CampaignID, Kind: "campaign", Status: "FINISHED", CreatedAt: finding.CreatedAt, Data: json.RawMessage(`{"findings":0}`)}
	if err := store.Save(context.Background(), parent); err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(finding)
	if err != nil {
		t.Fatal(err)
	}
	row := model.GRPCObject{ID: finding.ID, Kind: "finding", ParentID: finding.CampaignID, Status: "CONFIRMED", CreatedAt: finding.CreatedAt, Data: data}
	if err := store.Save(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	fillCompletionQuota(t, d)
	reproduced := true
	finding.Reproduced = &reproduced
	finding.ReproductionCalls = 9
	finding.ReproductionStats = model.GRPCReplayStats{Attempts: 9, HeadersSent: 9, MessagesSent: 9, HeadersReceived: 9, MessagesReceived: 9}
	row.Data, err = json.Marshal(finding)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(context.Background(), row); err != nil {
		t.Fatal("terminal gRPC statistics rejected", err)
	}
	var saved model.GRPCFinding
	var savedData []byte
	if err := d.DB.Get(&savedData, `SELECT data FROM grpc_objects WHERE id=$1`, row.ID); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(savedData, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Reproduced == nil || !*saved.Reproduced || saved.ReproductionCalls != 9 || saved.ReproductionStats.Attempts != 9 {
		t.Fatal("reproduction outcome lost", saved)
	}
	assertBatchQuota(t, d)
	var extra map[string]any
	if err := json.Unmarshal(row.Data, &extra); err != nil {
		t.Fatal(err)
	}
	extra["unknown_evidence"] = strings.Repeat("x", 1024)
	row.Data, err = json.Marshal(extra)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(context.Background(), row); !errors.Is(err, model.ErrStorageLimit) {
		t.Fatal("finding evidence bypassed quota", err)
	}
	assertBatchQuota(t, d)
}

func TestLiveCompletionQuotaMigrationRoundtrip(t *testing.T) {
	d := completionQuotaDatabase(t)
	// Include nested metadata so both migration directions must reconcile existing rows.
	if _, err := d.DB.Exec(`INSERT INTO crawl_jobs(id,status,created_at,updated_at,snapshot) VALUES($1,'RUNNING',now(),now(),'{"status":"RUNNING","stats":{"requests":12},"messages":["diagnostic"],"target_url":"https://crawl.test"}')`, uuid.NewString()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"038_completion_quota.down.sql", "038_completion_quota.up.sql"} {
		sql, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.DB.Exec(string(sql)); err != nil {
			t.Fatal(name, err)
		}
		assertBatchQuota(t, d)
	}
}
