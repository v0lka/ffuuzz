package db

import (
	"context"
	"errors"
	"testing"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Both publication paths commit their finding, receipt and run counter together.
func TestLiveFindingPublicationCountersAreAtomicAndIdempotent(t *testing.T) {
	d := performanceDatabase(t)
	store := d.NewFindingStore(zerolog.Nop())
	ctx := context.Background()
	for _, batch := range []bool{false, true} {
		name := "single"
		if batch {
			name = "batch"
		}
		t.Run(name, func(t *testing.T) {
			findings, artifacts := batchFindingFixture(t, d, 3)
			campaign := findings[0].CampaignID
			run := uuid.NewString()
			if _, err := d.DB.Exec(`INSERT INTO campaign_runs(id,campaign_id,status,created_at,seed,config_version,algorithm_version,config,recording_ids) VALUES($1,$2,'RUNNING',now(),1,1,'fixture','{}','[]')`, run, campaign); err != nil {
				t.Fatal(err)
			}
			if _, err := d.DB.Exec(`UPDATE campaigns SET status='RUNNING',active_run_id=$1 WHERE id=$2`, run, campaign); err != nil {
				t.Fatal(err)
			}
			publish := func() []error {
				if batch {
					return store.CreateBatchWithArtifacts(ctx, findings, artifacts)
				}
				result := make([]error, len(findings))
				for i := range findings {
					result[i] = store.CreateWithArtifact(ctx, findings[i], artifacts[i])
				}
				return result
			}
			for _, err := range publish() {
				if err != nil {
					t.Fatal(err)
				}
			}
			for _, err := range publish() {
				if !errors.Is(err, model.ErrDuplicateFinding) {
					t.Fatal(err)
				}
			}
			var campaignCount, runCount, rows, receipts int
			if err := d.DB.Get(&campaignCount, `SELECT findings_total FROM campaigns WHERE id=$1`, campaign); err != nil {
				t.Fatal(err)
			}
			if err := d.DB.Get(&runCount, `SELECT findings_total FROM campaign_runs WHERE id=$1`, run); err != nil {
				t.Fatal(err)
			}
			if err := d.DB.Get(&rows, `SELECT count(*) FROM findings WHERE campaign_id=$1`, campaign); err != nil {
				t.Fatal(err)
			}
			if err := d.DB.Get(&receipts, `SELECT count(*) FROM artifacts a JOIN findings f ON f.id=a.finding_id WHERE f.campaign_id=$1`, campaign); err != nil {
				t.Fatal(err)
			}
			if campaignCount != 3 || runCount != 3 || rows != 3 || receipts != 3 {
				t.Fatal(campaignCount, runCount, rows, receipts)
			}
		})
	}
}

// A rejected counter update cannot leave durable evidence with a missing aggregate.
func TestLiveFindingCounterFailureRollsBackPublication(t *testing.T) {
	d := performanceDatabase(t)
	store := d.NewFindingStore(zerolog.Nop())
	for _, batch := range []bool{false, true} {
		name := "single"
		if batch {
			name = "batch"
		}
		t.Run(name, func(t *testing.T) {
			findings, artifacts := batchFindingFixture(t, d, 2)
			campaign := findings[0].CampaignID
			// Integer overflow rejects the aggregate after the finding/receipt INSERTs.
			if _, err := d.DB.Exec(`UPDATE campaigns SET findings_total=2147483647 WHERE id=$1`, campaign); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			var failures []error
			if batch {
				failures = store.CreateBatchWithArtifacts(ctx, findings, artifacts)
			} else {
				failures = []error{store.CreateWithArtifact(ctx, findings[0], artifacts[0])}
			}
			for _, err := range failures {
				if !errors.Is(err, model.ErrFindingRejected) {
					t.Fatal("uncertain rejection", err)
				}
			}
			var rows, count int
			if err := d.DB.Get(&rows, `SELECT count(*) FROM findings WHERE campaign_id=$1`, campaign); err != nil {
				t.Fatal(err)
			}
			if err := d.DB.Get(&count, `SELECT findings_total FROM campaigns WHERE id=$1`, campaign); err != nil {
				t.Fatal(err)
			}
			if rows != 0 || count != 2147483647 {
				t.Fatal("partial publication survived", rows, count)
			}
		})
	}
}
