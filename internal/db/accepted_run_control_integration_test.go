package db

import (
	"context"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"
)

// A committed Start is cancellable without a campaign_run row or free journal capacity.
func TestLiveAcceptedStartReservesControlBeforeRun(t *testing.T) {
	raw, err := sqlx.Connect("postgres", migrationFixture(t, 42))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := raw.Close(); err != nil {
			t.Error(err)
		}
	}()
	d := &Database{DB: raw}
	ctx := context.Background()
	ledger := NewOperationStore(raw)
	controls := d.NewRunControlStore()
	c := model.Campaign{ID: uuid.NewString(), Name: "reserved start", Status: model.CampaignCreated, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	cs := NewCampaignStore(raw, zerolog.Nop())
	if err := cs.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	o := controlReceipt("start_campaign")
	o.ResourceID = c.ID
	o.RunID = o.ID
	first, created, err := ledger.Claim(ctx, o)
	if err != nil || !created || first.RunID != o.RunID {
		t.Fatal(first, created, err)
	}
	retry := o
	retry.ID, retry.RunID = uuid.NewString(), ""
	retry.RunID = retry.ID
	same, created, err := ledger.Claim(ctx, retry)
	if err != nil || created || same.RunID != o.RunID {
		t.Fatal(same, created, err)
	}
	// Full reservation capacity rejects a new Start atomically, while this run can proceed.
	if _, err := raw.Exec(`UPDATE run_control_budget SET max_rows=used_rows`); err != nil {
		t.Fatal(err)
	}
	rejected := controlReceipt("start_campaign")
	rejected.RunID = rejected.ID
	rejected.ResourceID = c.ID
	if _, _, err := ledger.Claim(ctx, rejected); operations.PublicError(err).Code != "STORAGE_LIMIT" {
		t.Fatal("unreserved start admitted", err)
	}
	if got, err := ledger.Get(ctx, rejected.ID); err != nil || got != nil {
		t.Fatal("rejected start left a receipt", got, err)
	}
	var count int
	if err := raw.Get(&count, `SELECT count(*) FROM campaign_runs`); err != nil || count != 0 {
		t.Fatal(count, err)
	}
	if _, err := raw.Exec(`UPDATE storage_budget SET max_rows=used_rows,max_bytes=GREATEST(used_bytes,1)`); err != nil {
		t.Fatal(err)
	}
	locked, err := raw.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = locked.Rollback() }()
	if _, err := locked.Exec(`SELECT id FROM storage_budget WHERE id FOR UPDATE`); err != nil {
		t.Fatal(err)
	}
	bounded, cancel := context.WithTimeout(ctx, time.Second)
	stop, err := controls.Request(bounded, "http", c.ID, o.RunID)
	cancel()
	if err != nil || stop == nil || !stop.Requested || stop.ID == o.ID {
		t.Fatal(stop, err)
	}
	if err := locked.Rollback(); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE storage_budget SET max_rows=1000000,max_bytes=1073741824`); err != nil {
		t.Fatal(err)
	}
	// Creating a run reuses the slot and preserves the already committed Stop.
	run := model.CampaignRun{ID: o.RunID, CampaignID: c.ID, CreatedAt: time.Now().UTC(), Seed: 17, ConfigVersion: model.CampaignRunConfigVersion, AlgorithmVersion: model.CampaignRunAlgorithmVersion, Config: c.Config, RecordingIDs: []string{}}
	if err := cs.BeginRun(ctx, &c, run); err != nil {
		t.Fatal(err)
	}
	retained, err := controls.ForRun(ctx, "http", c.ID, o.RunID)
	if err != nil || !retained.Requested {
		t.Fatal(retained, err)
	}
	if err := raw.Get(&count, `SELECT used_rows FROM run_control_budget WHERE id`); err != nil || count != 1 {
		t.Fatal("duplicate reservation", count, err)
	}
	o.Status = "COMPLETED"
	if err := ledger.Update(ctx, o); err != nil {
		t.Fatal(err)
	}
	retained, err = controls.ForRun(ctx, "http", c.ID, o.RunID)
	if err != nil || retained.Closed {
		t.Fatal("acceptance closed an active run", retained, err)
	}
	if err := cs.CompleteRun(ctx, o.RunID, model.CampaignStopped, model.ExecutionStats{}, "user_stop"); err != nil {
		t.Fatal(err)
	}
	retained, err = controls.ForRun(ctx, "http", c.ID, o.RunID)
	if err != nil || !retained.Closed {
		t.Fatal(retained, err)
	}
	assertBatchQuota(t, d)
	// Failed preparations close their reservation, and deleting history releases capacity.
	if _, err := raw.Exec(`UPDATE run_control_budget SET max_rows=100000`); err != nil {
		t.Fatal(err)
	}
	failed := controlReceipt("start_campaign")
	failed.ResourceID = c.ID
	failed.RunID = failed.ID
	if _, _, err := ledger.Claim(ctx, failed); err != nil {
		t.Fatal(err)
	}
	failed.Status, failed.ErrorCode = "FAILED", "CANCELED"
	if err := ledger.Update(ctx, failed); err != nil {
		t.Fatal(err)
	}
	if got, err := controls.ForRun(ctx, "http", c.ID, failed.RunID); err != nil || got == nil || !got.Closed {
		t.Fatal(got, err)
	}
	if _, err := raw.Exec(`DELETE FROM operation_requests WHERE id=$1`, failed.ID); err != nil {
		t.Fatal(err)
	}
	if got, err := controls.ForRun(ctx, "http", c.ID, failed.RunID); err != nil || got != nil {
		t.Fatal(got, err)
	}
	assertBatchQuota(t, d)
}

// Upgrading retained receipts never changes old run identity or the selected quota limits.
func TestLiveAcceptedRunMigrationRoundTrip(t *testing.T) {
	raw, err := sqlx.Connect("postgres", migrationFixture(t, 41))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := raw.Close(); err != nil {
			t.Error(err)
		}
	}()
	ledger := NewOperationStore(raw)
	for _, kind := range []string{"start_campaign", "stop_campaign"} {
		if _, _, err := ledger.Claim(context.Background(), controlReceipt(kind)); err != nil {
			t.Fatal(err)
		}
	}
	const snapshot = `SELECT jsonb_build_object('operations',(SELECT jsonb_agg(o ORDER BY id) FROM operation_requests o),'data',(SELECT to_jsonb(b) FROM storage_budget b),'control',(SELECT to_jsonb(b) FROM control_budget b))::text`
	var before, after string
	if err := raw.Get(&before, snapshot); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"042_accepted_run_control.up.sql", "042_accepted_run_control.down.sql", "042_accepted_run_control.up.sql"} {
		data, err := migrationsFS.ReadFile("migrations/" + file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := raw.Exec(string(data)); err != nil {
			t.Fatal(file, err)
		}
		if file == "042_accepted_run_control.down.sql" {
			if err := raw.Get(&after, snapshot); err != nil || before != after {
				t.Fatal("rollback changed retained data", before, after, err)
			}
		}
		assertBatchQuota(t, &Database{DB: raw})
	}
}

// The accepted identity is visible while the application is blocked before engine admission.
type gatedStartReader struct {
	*CampaignStore
	entered chan struct{}
}

func (s *gatedStartReader) GetByID(ctx context.Context, id string) (*model.Campaign, error) {
	close(s.entered)
	<-ctx.Done()
	return nil, ctx.Err()
}
func TestLiveStopCancelsAcceptedStartBeforeCampaignRead(t *testing.T) {
	raw, err := sqlx.Connect("postgres", migrationFixture(t, 42))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := raw.Close(); err != nil {
			t.Error(err)
		}
	}()
	d := &Database{DB: raw}
	cs := NewCampaignStore(raw, zerolog.Nop())
	ctx := context.Background()
	c := model.Campaign{ID: uuid.NewString(), Name: "queued cancellation", Status: model.CampaignCreated, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := cs.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	reader := &gatedStartReader{CampaignStore: cs, entered: make(chan struct{})}
	service, err := operations.New(operations.Config{Ledger: NewOperationStore(raw), Campaigns: reader, RunControls: d.NewRunControlStore(), CancelRun: func(model.RunControl) {}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := service.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	start, err := service.SubmitCampaignStart(ctx, operations.CampaignAction{CampaignID: c.ID, RequestKey: "real-queued-start"})
	if err != nil || start.RunID == "" {
		t.Fatal(start, err)
	}
	select {
	case <-reader.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("preparation did not begin")
	}
	if _, err := service.SubmitCampaignStop(ctx, operations.CampaignAction{CampaignID: c.ID, RunID: start.RunID, RequestKey: "real-queued-stop"}); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		result, err := service.Operation(ctx, start.ID)
		if err != nil {
			t.Fatal(err)
		}
		if result.Status == "FAILED" && result.ErrorCode == "CANCELED" {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("queued preparation ignored Stop")
}
