package db

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

func stagedInputFixture(t *testing.T, d *Database) (*CampaignStore, model.CampaignRun, corpus.MemorySource) {
	t.Helper()
	store := NewCampaignStore(d.DB, zerolog.Nop())
	c := model.Campaign{ID: uuid.NewString(), Name: "staged inputs", Status: model.CampaignCreated, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(), Config: model.CampaignConfig{Reproducibility: model.RunInputRetention{RetainInputs: true}}}
	if err := store.Create(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, c.ID) })
	run := model.CampaignRun{ID: uuid.NewString(), CampaignID: c.ID, CreatedAt: time.Now().UTC(), Seed: 17, ConfigVersion: model.CampaignRunConfigVersion, AlgorithmVersion: model.CampaignRunAlgorithmVersion, Config: c.Config, RecordingIDs: []string{}}
	if err := store.BeginRun(context.Background(), &c, run); err != nil {
		t.Fatal(err)
	}
	// Cross a COPY buffer boundary and include characters requiring protocol escaping.
	source := corpus.MemorySource{Sessions: []model.RecordingSession{
		{ID: uuid.NewString(), Kind: model.RecordingIndependent, Target: model.TargetInfo{Scheme: "http", Host: "fixture.invalid", Port: 80}, Entries: []model.Exchange{{RequestID: "first", Request: model.RequestData{Method: "POST", Path: "/a%2Fb", Headers: map[string][]string{"X-Test": {"line\n\t\\\x00雪"}}, BodyB64: strings.Repeat("c3ludGhldGlj", 6000)}}}},
		{ID: uuid.NewString(), Kind: model.RecordingScenario, Entries: []model.Exchange{{RequestID: "second"}, {RequestID: "third"}}},
	}}
	return store, run, source
}

func visitInputFixture(source corpus.MemorySource) func(func(model.RecordingSession) error) error {
	return func(consume func(model.RecordingSession) error) error {
		for _, session := range source.Sessions {
			if err := consume(session); err != nil {
				return err
			}
		}
		return nil
	}
}

func assertNoStagedPublication(t *testing.T, d *Database, id string) {
	t.Helper()
	var count int
	var digest string
	if err := d.DB.Get(&count, `SELECT (SELECT count(*) FROM campaign_run_inputs WHERE run_id=$1)+(SELECT count(*) FROM campaign_run_input_sessions WHERE run_id=$1)`, id); err != nil || count != 0 {
		t.Fatal("partial inputs became visible", count, err)
	}
	if err := d.DB.Get(&digest, `SELECT corpus_sha256 FROM campaign_runs WHERE id=$1`, id); err != nil || digest != "" {
		t.Fatal("failed preparation published a digest", digest, err)
	}
}

// Blocked input production must leave both ordinary commands and run finalization available.
func TestLiveRunInputStagingDoesNotLockDataOrRun(t *testing.T) {
	d := performanceDatabase(t)
	store, run, source := stagedInputFixture(t, d)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	entered, resume, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		done <- store.SaveRunInputs(ctx, run.ID, source.Digest(), nil, func(consume func(model.RecordingSession) error) error {
			if err := consume(source.Sessions[0]); err != nil {
				return err
			}
			close(entered)
			select {
			case <-resume:
				return consume(source.Sessions[1])
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	t.Cleanup(func() { cancel(); <-finished })
	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("staging did not start")
	}
	// A fresh ordinary command shares the data quota, unlike the reserved stop lane.
	commandCtx, stop := context.WithTimeout(ctx, time.Second)
	defer stop()
	ledger := NewOperationStore(d.DB)
	command := controlReceipt("start_campaign")
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM operation_requests WHERE id=$1`, command.ID) })
	if _, created, err := ledger.Claim(commandCtx, command); err != nil || !created {
		t.Fatal("preparation blocked ordinary admission", err)
	}
	assertNoStagedPublication(t, d, run.ID)
	if err := store.CompleteRun(commandCtx, run.ID, model.CampaignStopped, model.ExecutionStats{}, "USER_STOP"); err != nil {
		t.Fatal("preparation blocked run completion", err)
	}
	close(resume)
	err := <-done
	if !errors.Is(err, sql.ErrNoRows) {
		t.Fatal("stopped run accepted late inputs", err)
	}
	assertNoStagedPublication(t, d, run.ID)
}

// Preparation failures leave no retained payload, quota charge or poisoned temporary table.
func TestLiveRunInputStagingRollbackAndRetry(t *testing.T) {
	for _, mode := range []string{"producer", "digest", "cancel", "empty"} {
		t.Run(mode, func(t *testing.T) {
			d := performanceDatabase(t)
			store, run, source := stagedInputFixture(t, d)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			want := errors.New("producer failed")
			var before, after int64
			if err := d.DB.Get(&before, `SELECT used_bytes FROM storage_budget WHERE id`); err != nil {
				t.Fatal(err)
			}
			err := store.SaveRunInputs(ctx, run.ID, source.Digest(), nil, func(consume func(model.RecordingSession) error) error {
				if mode == "empty" {
					return nil
				}
				if err := consume(source.Sessions[0]); err != nil {
					return err
				}
				if mode == "cancel" {
					cancel()
					return ctx.Err()
				}
				if mode == "producer" {
					return want
				}
				return nil
			})
			if err == nil || mode == "producer" && !errors.Is(err, want) || mode == "cancel" && !errors.Is(err, context.Canceled) {
				t.Fatal("preparation failure was hidden", err)
			}
			assertNoStagedPublication(t, d, run.ID)
			if err := d.DB.Get(&after, `SELECT used_bytes FROM storage_budget WHERE id`); err != nil || after != before {
				t.Fatal("rolled back staging charged quota", before, after, err)
			}
			if err := store.SaveRunInputs(context.Background(), run.ID, source.Digest(), nil, visitInputFixture(source)); err != nil {
				t.Fatal("retry after rollback failed", err)
			}
		})
	}
}

// Simultaneous callers may stage separately, but publish only one immutable archive.
func TestLiveRunInputConcurrentPublication(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(map[bool]string{false: "same", true: "different-plan"}[conflict], func(t *testing.T) {
			d := performanceDatabase(t)
			store, run, source := stagedInputFixture(t, d)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			entered, resume, done := make(chan struct{}, 2), make(chan struct{}), make(chan error, 2)
			var workers sync.WaitGroup
			for i := range 2 {
				workers.Add(1)
				go func() {
					defer workers.Done()
					plan := json.RawMessage(`{"operators":[]}`)
					if conflict && i == 1 {
						plan = json.RawMessage(`{"operators":["other"]}`)
					}
					done <- store.SaveRunInputs(ctx, run.ID, source.Digest(), plan, func(consume func(model.RecordingSession) error) error {
						entered <- struct{}{}
						select {
						case <-resume:
							return visitInputFixture(source)(consume)
						case <-ctx.Done():
							return ctx.Err()
						}
					})
				}()
			}
			t.Cleanup(func() { cancel(); workers.Wait() })
			for range 2 {
				select {
				case <-entered:
				case <-ctx.Done():
					t.Fatal("concurrent preparation was serialized")
				}
			}
			close(resume)
			failures := 0
			for range 2 {
				if err := <-done; err != nil {
					if !conflict || err.Error() != "saved run inputs differ" {
						t.Fatal(err)
					}
					failures++
				}
			}
			if conflict && failures != 1 {
				t.Fatal("conflicting plans did not choose exactly one publication")
			}
			var count int
			if err := d.DB.Get(&count, `SELECT count(*) FROM campaign_run_input_sessions WHERE run_id=$1`, run.ID); err != nil || count != len(source.Sessions) {
				t.Fatal("duplicate or partial corpus", count, err)
			}
			// Lost acknowledgements preserve TTL and never invoke the input producer again.
			var expires, retried time.Time
			var plan json.RawMessage
			if err := d.DB.QueryRow(`SELECT expires_at,plan FROM campaign_run_inputs WHERE run_id=$1`, run.ID).Scan(&expires, &plan); err != nil {
				t.Fatal(err)
			}
			if err := store.SaveRunInputs(ctx, run.ID, source.Digest(), plan, func(func(model.RecordingSession) error) error {
				return errors.New("published corpus was requested again")
			}); err != nil {
				t.Fatal(err)
			}
			if err := d.DB.Get(&retried, `SELECT expires_at FROM campaign_run_inputs WHERE run_id=$1`, run.ID); err != nil || !retried.Equal(expires) {
				t.Fatal("retry extended input retention", err)
			}
			if err := store.CompleteRun(ctx, run.ID, model.CampaignFinished, model.ExecutionStats{}, "COMPLETED"); err != nil {
				t.Fatal(err)
			}
			var restored []model.RecordingSession
			if _, err := store.ReadRunInputs(ctx, run.CampaignID, run.ID, model.DefaultStorageLimits(), func(session model.RecordingSession) error {
				restored = append(restored, session)
				return nil
			}); err != nil || !reflect.DeepEqual(restored, source.Sessions) {
				t.Fatal("COPY changed exact corpus bytes or order", err)
			}
		})
	}
}

// Let the archive header fit, then reject the payload statement and roll back both.
func TestLiveRunInputPublicationQuotaFailureRestoresAllRows(t *testing.T) {
	d := performanceDatabase(t)
	store, run, source := stagedInputFixture(t, d)
	ctx := context.Background()
	var limit, beforeBytes, beforeRows int64
	if err := d.DB.QueryRow(`SELECT max_rows,used_bytes,used_rows FROM storage_budget WHERE id`).Scan(&limit, &beforeBytes, &beforeRows); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`UPDATE storage_budget SET max_rows=$1 WHERE id`, limit) })
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_rows=used_rows+1 WHERE id`); err != nil {
		t.Fatal(err)
	}
	visited := 0
	err := store.SaveRunInputs(ctx, run.ID, source.Digest(), nil, func(consume func(model.RecordingSession) error) error {
		for _, session := range source.Sessions {
			if err := consume(session); err != nil {
				return err
			}
			visited++
		}
		return nil
	})
	if !errors.Is(err, model.ErrStorageLimit) || visited != len(source.Sessions) {
		t.Fatal("payload did not reach authoritative quota validation", visited, err)
	}
	assertNoStagedPublication(t, d, run.ID)
	var afterBytes, afterRows int64
	if err := d.DB.QueryRow(`SELECT used_bytes,used_rows FROM storage_budget WHERE id`).Scan(&afterBytes, &afterRows); err != nil || beforeBytes != afterBytes || beforeRows != afterRows {
		t.Fatal("failed publication changed accounting", beforeBytes, afterBytes, beforeRows, afterRows, err)
	}
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_rows=$1 WHERE id`, limit); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveRunInputs(ctx, run.ID, source.Digest(), nil, visitInputFixture(source)); err != nil {
		t.Fatal("quota rejection left unrecoverable preparation", err)
	}
}
