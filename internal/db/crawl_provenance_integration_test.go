package db

import (
	"context"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Existing crawl captures exercise both structural accounting and backfill triggers.
func TestLiveCrawlProvenanceMigrationPreservesQuota(t *testing.T) {
	d := completionQuotaDatabase(t, 42)
	ctx := context.Background()
	jobID, recordingID := uuid.NewString(), uuid.NewString()
	if _, err := d.DB.Exec(`INSERT INTO crawl_jobs(id,status,created_at,updated_at,snapshot)
	 VALUES($1,'FINISHED',now(),now(),jsonb_build_object('recording_ids',jsonb_build_array($2::text)))`, jobID, recordingID); err != nil {
		t.Fatal(err)
	}
	seed := model.RecordingSession{ID: recordingID, SchemaVersion: 1, Source: "crawl", Kind: model.RecordingScenario, CreatedAt: time.Now(), Target: model.TargetInfo{Scheme: "https", Host: "historical-crawl.test", Port: 443, Path: "/"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now(), Request: model.RequestData{Method: "GET", Path: "/"}}}}
	if _, err := NewRecordingStore(d.DB, zerolog.Nop()).Upsert(ctx, seed); err != nil {
		t.Fatal(err)
	}
	assertBatchQuota(t, d)
	fillCompletionQuota(t, d)
	for _, name := range []string{"043_crawl_provenance.up.sql", "043_crawl_provenance.down.sql", "043_crawl_provenance.up.sql"} {
		source, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.DB.Exec(string(source)); err != nil {
			t.Fatal(name, err)
		}
		assertBatchQuota(t, d)
	}
	var got string
	if err := d.DB.Get(&got, `SELECT crawl_job_id FROM recordings WHERE id=$1`, recordingID); err != nil || got != jobID {
		t.Fatal("historical capture lost its crawl", got, err)
	}
}

// A crash between capture and progress must never orphan a recorded request from its job.
func TestLiveCrawlCaptureProvenanceIsAtomicAndSurvivesStaleProgress(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	jobs, recordings := NewCrawlStore(d.DB), d.NewRecordingStore(zerolog.Nop())
	job := model.CrawlJob{ID: uuid.NewString(), Status: model.CrawlRunning, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := jobs.Create(ctx, job); err != nil {
		t.Fatal(err)
	}
	seed := model.RecordingSession{ID: uuid.NewString(), SchemaVersion: 1, CreatedAt: time.Now(), Target: model.TargetInfo{Scheme: "https", Host: "atomic-crawl.test", Port: 443, Path: "/"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now(), Request: model.RequestData{Method: "GET", Path: "/"}}}}
	t.Cleanup(func() {
		_, _ = d.DB.Exec("DELETE FROM recordings WHERE id=$1", seed.ID)
		_, _ = d.DB.Exec("DELETE FROM crawl_jobs WHERE id=$1", job.ID)
	})
	// A failed association rolls back the traffic inserted earlier in that transaction.
	if _, err := recordings.AppendCrawlSession(ctx, uuid.NewString(), seed); err == nil {
		t.Fatal("missing job accepted")
	}
	if got, err := recordings.GetByID(ctx, seed.ID, false, 0); err != nil || got != nil {
		t.Fatal("orphan traffic committed", got, err)
	}
	for range 2 {
		if _, err := recordings.AppendCrawlSession(ctx, job.ID, seed); err != nil {
			t.Fatal(err)
		}
	}
	// Deliberately overwrite the progress with a pre-capture snapshot, as after an uncertain write.
	if err := jobs.Update(ctx, job); err != nil {
		t.Fatal(err)
	}
	saved, err := jobs.GetByID(ctx, job.ID)
	if err != nil || saved.Stats.Recorded != 1 || len(saved.RecordingIDs) != 1 || saved.RecordingIDs[0] != seed.ID {
		t.Fatal(saved, err)
	}
	if err := jobs.RecoverInterrupted(ctx); err != nil {
		t.Fatal(err)
	}
	saved, err = jobs.GetByID(ctx, job.ID)
	if err != nil || saved.Status != model.CrawlFailed || saved.Stats.Recorded != 1 || saved.RecordingIDs[0] != seed.ID {
		t.Fatal(saved, err)
	}
	assertBatchQuota(t, d)
}

func TestLiveRecordingOriginFilterIsIdenticalForListAndExport(t *testing.T) {
	d := performanceDatabase(t)
	store := d.NewRecordingStore(zerolog.Nop())
	ctx := context.Background()
	host := uuid.NewString() + ".origin.test"
	t.Cleanup(func() { _, _ = d.DB.Exec("DELETE FROM recordings WHERE target_host=$1", host) })
	selected := ""
	for _, origin := range []model.TargetInfo{{Scheme: "http", Port: 80}, {Scheme: "https", Port: 443}, {Scheme: "https", Port: 8443}, {Scheme: "http", Port: 8443}} {
		origin.Host = host
		origin.Path = "/api/"
		seed := model.RecordingSession{ID: uuid.NewString(), SchemaVersion: 1, CreatedAt: time.Now(), Target: origin, Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now(), Request: model.RequestData{Method: "GET", Path: "/api/"}}}}
		if _, err := store.Upsert(ctx, seed); err != nil {
			t.Fatal(err)
		}
		if origin.Scheme == "https" && origin.Port == 8443 {
			selected = seed.ID
		}
	}
	filter := model.RecordingFilter{Scheme: "https", Host: host, Port: 8443, PathPrefix: "/api/"}
	rows, err := store.List(ctx, 50, 0, filter)
	if err != nil || len(rows) != 1 || rows[0].ID != selected {
		t.Fatal(rows, err)
	}
	visits := 0
	err = store.WalkExport(ctx, filter, func(recording model.RecordingSession, _ *model.Exchange) error {
		visits++
		if recording.ID != selected {
			t.Error("foreign origin exported", recording.Target)
		}
		return nil
	})
	if err != nil || visits != 1 {
		t.Fatal(visits, err)
	}
}
