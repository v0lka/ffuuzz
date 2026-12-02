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
	"github.com/rs/zerolog"
)

// Exercise actual PostgreSQL triggers, frozen inputs, observation history and guarded replay writes.
func TestLiveCampaignRunHistoryAndReplayAttempts(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	cs := NewCampaignStore(d.DB, zerolog.Nop())
	fs := d.NewFindingStore(zerolog.Nop())
	c := model.Campaign{ID: uuid.NewString(), Name: "run history acceptance", Status: model.CampaignCreated, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(), Config: model.CampaignConfig{Limits: model.CampaignLimits{Workers: 1, MaxTests: 1, ReqTimeoutMs: 1000}}}
	if err := cs.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, query := range []string{"DELETE FROM findings WHERE campaign_id=$1", "DELETE FROM campaigns WHERE id=$1"} {
			if _, err := d.DB.Exec(query, c.ID); err != nil {
				t.Errorf("clean run history fixture: %v", err)
			}
		}
	})
	findingID := uuid.NewString()
	var previous model.CampaignRun
	for i := 0; i < 2; i++ {
		fresh, err := cs.GetByID(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		r := model.CampaignRun{ID: uuid.NewString(), CampaignID: c.ID, CreatedAt: time.Now().UTC(), Seed: int64(i + 1), ConfigVersion: 1, AlgorithmVersion: model.CampaignRunAlgorithmVersion, Config: fresh.Config, RecordingIDs: []string{}}
		if i == 0 {
			r.Build = &model.BuildInfo{Release: "dev", GoVersion: "go1.27.2", SourceSHA256: strings.Repeat("a", 64)}
		}
		if err = cs.BeginRun(ctx, fresh, r); err != nil {
			t.Fatal(err)
		}
		// The historical build is persisted independently and cannot be rewritten later.
		saved, err := cs.GetRun(ctx, c.ID, r.ID)
		if err != nil || saved == nil || (i == 0 && (saved.Build == nil || saved.Build.SourceSHA256 != r.Build.SourceSHA256)) || (i == 1 && saved.Build != nil) {
			t.Fatal("build history changed", saved, err)
		}
		if _, err := d.DB.Exec(`UPDATE campaign_runs SET build_info='{"release":"dev","go_version":"go1.27.2"}'::jsonb WHERE id=$1`, r.ID); err == nil {
			t.Fatal("build identity is mutable")
		}
		if err = cs.PrepareRun(ctx, r.ID, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"); err != nil {
			t.Fatal(err)
		}
		if ok, err := cs.UpdateStatus(ctx, c.ID, model.CampaignStarting, model.CampaignRunning); err != nil || !ok {
			t.Fatal(ok, err)
		}
		if i == 0 {
			f := model.Finding{ID: findingID, CampaignID: c.ID, Type: model.FindingServerError, Status: model.FindingUnconfirmed, Signature: "stable-signature", CreatedAt: time.Now()}
			if err = fs.Create(ctx, f); err != nil {
				t.Fatal(err)
			}
			// List and detail retain the same persisted first-discovery run identity.
			detail, readErr := fs.GetByID(ctx, findingID)
			if readErr != nil || detail == nil || detail.RunID != r.ID {
				t.Fatal("finding detail lost run identity", detail, readErr)
			}
			page, readErr := fs.ListAll(ctx, c.ID, "", "", nil, 50, 0)
			if readErr != nil || len(page) != 1 || page[0].RunID != detail.RunID {
				t.Fatal("finding list disagrees with detail run identity", page, readErr)
			}
		} else {
			if err = fs.ObserveRunFinding(ctx, r.ID, c.ID, "stable-signature"); err != nil {
				t.Fatal(err)
			}
		}
		if err = cs.IncrementTests(ctx, c.ID, 1); err != nil {
			t.Fatal(err)
		}
		stats := model.ExecutionStats{Available: true, TasksCompleted: 1, RequestsSent: int64(i + 1)}
		for range 2 {
			if err = cs.CompleteRun(ctx, r.ID, model.CampaignFinished, stats, "COMPLETED"); err != nil {
				t.Fatal(err)
			}
		}
		if i == 1 {
			old, err := cs.GetRun(ctx, c.ID, previous.ID)
			if err != nil || old.Execution.RequestsSent != 1 {
				t.Fatal("prior run overwritten", old, err)
			}
		}
		previous = r
	}
	runs, err := cs.ListRuns(ctx, c.ID, 50, 0)
	if err != nil || len(runs) != 2 {
		t.Fatal(runs, err)
	}
	for _, r := range runs {
		if r.TestsDone != 1 || r.Status != model.CampaignFinished {
			t.Fatal(r)
		}
	}
	var observations int
	if err = d.DB.Get(&observations, "SELECT count(*) FROM finding_occurrences WHERE finding_id=$1", findingID); err != nil || observations != 2 {
		t.Fatal(observations, err)
	}
	// Immutable configuration is enforced in storage, not only in the API.
	if _, err = d.DB.Exec("UPDATE campaign_runs SET seed=999 WHERE id=$1", previous.ID); err == nil || !strings.Contains(err.Error(), "immutable campaign run inputs") {
		t.Fatal("run identity mutated")
	}
	attempt, err := fs.EnqueueReproduce(ctx, findingID, 1)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := fs.ClaimReproduction(ctx)
	if err != nil || claimed == nil || claimed.ID != attempt.ID {
		t.Fatal(claimed, err)
	}
	claimed.Status = model.ReproduceInconclusive
	claimed.Result = model.ReproductionResult{Verdict: "unstable_control", Runs: 1}
	if err = fs.CompleteReproduction(ctx, *claimed); err != nil {
		t.Fatal(err)
	}
	next, err := fs.EnqueueReproduce(ctx, findingID, 1)
	if err != nil || next.ID == attempt.ID {
		t.Fatal(next, err)
	}
	if err = fs.CompleteReproduction(ctx, *claimed); !errors.Is(err, model.ErrReproductionConflict) {
		t.Fatal("old attempt changed new queue", err)
	}
	got, err := fs.GetByID(ctx, findingID)
	if err != nil || got.ReproduceAttemptID != next.ID || got.ReproduceStatus != "ENQUEUED" || got.ReproduceResult != nil {
		t.Fatal(got, err)
	}
	raw, _ := json.Marshal(runs)
	if len(raw) == 0 {
		t.Fatal("empty history output")
	}
}
