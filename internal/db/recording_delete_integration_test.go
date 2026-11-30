package db

import (
	"context"
	"errors"
	"github.com/jmoiron/sqlx"
	"os"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

func TestLiveRecordingDeletionPreservesReferencesAndAtomicBatch(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	store := NewRecordingStore(d.DB, zerolog.Nop())
	for _, kind := range []string{"CREATED", "STARTING", "RUNNING", "STOPPING", "STOPPED", "FINISHED", "FAILED", "finding"} {
		t.Run(kind, func(t *testing.T) {
			cid, rid, free, fid := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
			host := rid + ".delete.invalid"
			status := kind
			if kind == "finding" {
				status = "FINISHED"
			}
			if _, err := d.DB.Exec("INSERT INTO campaigns(id,name,status) VALUES($1,'delete fixture',$2)", cid, status); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				_, _ = d.DB.Exec("DELETE FROM findings WHERE campaign_id=$1", cid)
				_, _ = d.DB.Exec("DELETE FROM campaigns WHERE id=$1", cid)
				_, _ = d.DB.Exec("DELETE FROM recordings WHERE target_host=$1", host)
			})
			for i, id := range []string{rid, free} {
				if _, err := d.DB.Exec("INSERT INTO recordings(id,created_at,target_scheme,target_host,target_port,target_path,entry_count) VALUES($1,now(),'http',$2,80,$3,1)", id, host, []string{"/a_%/linked", "/a_%/free"}[i]); err != nil {
					t.Fatal(err)
				}
				if _, err := d.DB.Exec("INSERT INTO exchanges(recording_id,request_id,started_at,duration_ms,req_method,req_path,resp_status,seq_order,req_body_b64) VALUES($1,'preserved',now(),1,'POST','/original',200,0,'YWJj')", id); err != nil {
					t.Fatal(err)
				}
			}
			if kind == "finding" {
				if _, err := d.DB.Exec("INSERT INTO findings(id,campaign_id,type,signature,method,endpoint,seed_recording_id) VALUES($1,$2,'SERVER_ERROR','delete-fixture','POST','/original',$3)", fid, cid, rid); err != nil {
					t.Fatal(err)
				}
			} else if _, err := d.DB.Exec("INSERT INTO campaign_recordings(campaign_id,recording_id) VALUES($1,$2)", cid, rid); err != nil {
				t.Fatal(err)
			}
			if ok, err := store.Delete(ctx, rid); ok || !errors.Is(err, model.ErrRecordingsInUse) {
				t.Fatal(ok, err)
			}
			if n, err := store.DeleteByPrefix(ctx, "http", host, 80, `/a_%`); n != 0 || !errors.Is(err, model.ErrRecordingsInUse) {
				t.Fatal(n, err)
			}
			var n int
			if err := d.DB.Get(&n, "SELECT count(*) FROM exchanges e JOIN recordings r ON r.id=e.recording_id WHERE r.target_host=$1", host); err != nil || n != 2 {
				t.Fatal("failed batch changed data", n, err)
			}
			if ok, err := store.Delete(ctx, free); err != nil || !ok {
				t.Fatal(ok, err)
			}
			if kind == "finding" {
				if _, err := d.DB.Exec("DELETE FROM findings WHERE id=$1", fid); err != nil {
					t.Fatal(err)
				}
			} else if _, err := d.DB.Exec("DELETE FROM campaign_recordings WHERE campaign_id=$1", cid); err != nil {
				t.Fatal(err)
			}
			if n, err := store.DeleteByPrefix(ctx, "http", host, 80, `/a_%`); err != nil || n != 1 {
				t.Fatal(n, err)
			}
			if ok, err := store.Delete(ctx, rid); err != nil || ok {
				t.Fatal(ok, err)
			}
			if n, err := store.DeleteByPrefix(ctx, "http", host, 80, ""); err != nil || n != 0 {
				t.Fatal(n, err)
			}
		})
	}
}

func TestLiveRecordingDeleteWaitsForConcurrentCampaignLink(t *testing.T) {
	d := performanceDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cid, rid := uuid.NewString(), uuid.NewString()
	if _, err := d.DB.Exec("INSERT INTO campaigns(id,name,status) VALUES($1,'concurrent link','STOPPED')", cid); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec("INSERT INTO recordings(id,created_at,target_scheme,target_host,target_port,target_path) VALUES($1,now(),'http',$2,80,'/')", rid, rid+".race.invalid"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.DB.Exec("DELETE FROM campaigns WHERE id=$1", cid)
		_, _ = d.DB.Exec("DELETE FROM recordings WHERE id=$1", rid)
	})
	writer, err := sqlx.Connect("postgres", os.Getenv("FFUUZZ_FIX_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Close() }()
	writer.SetMaxOpenConns(1)
	var pid int
	if err := writer.GetContext(ctx, &pid, "SELECT pg_backend_pid()"); err != nil {
		t.Fatal(err)
	}
	tx, err := d.DB.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "INSERT INTO campaign_recordings(campaign_id,recording_id) VALUES($1,$2)", cid, rid); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		ok, err := NewRecordingStore(writer, zerolog.Nop()).Delete(ctx, rid)
		if ok {
			result <- errors.New("deleted a concurrently linked recording")
			return
		}
		result <- err
	}()
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	for {
		var waiting bool
		if err := d.DB.GetContext(ctx, &waiting, "SELECT COALESCE(wait_event_type='Lock',false) FROM pg_stat_activity WHERE pid=$1", pid); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case err := <-result:
			t.Fatalf("deletion escaped uncommitted link: %v", err)
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		case <-ticker.C:
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-result:
		if !errors.Is(err, model.ErrRecordingsInUse) {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	var count int
	if err := d.DB.Get(&count, "SELECT count(*) FROM campaign_recordings WHERE campaign_id=$1 AND recording_id=$2", cid, rid); err != nil || count != 1 {
		t.Fatal("concurrent link lost", count, err)
	}
}
