package db

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

func TestLiveReportRunFindingRefsRetainsDeletedDetailsAndExactMembership(t *testing.T) {
	database := performanceDatabase(t)
	ctx := context.Background()
	store, findings := NewCampaignStore(database.DB, zerolog.Nop()), database.NewFindingStore(zerolog.Nop())
	campaign, otherCampaign := uuid.NewString(), uuid.NewString()
	for _, id := range []string{campaign, otherCampaign} {
		if _, err := database.DB.ExecContext(ctx, `INSERT INTO campaigns(id,name) VALUES($1,'report orphan membership fixture')`, id); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := database.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, id); err != nil {
				t.Error(err)
			}
			if _, err := database.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, id); err != nil {
				t.Error(err)
			}
		})
	}
	run, previousRun, otherRun := uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, execution := range []struct{ id, campaign string }{{run, campaign}, {previousRun, campaign}, {otherRun, otherCampaign}} {
		if _, err := database.DB.ExecContext(ctx, `INSERT INTO campaign_runs(id,campaign_id,status,created_at,seed,config_version,algorithm_version,config,recording_ids) VALUES($1,$2,'FINISHED',now(),1,1,'report-fixture/1','{}','[]')`, execution.id, execution.campaign); err != nil {
			t.Fatal(err)
		}
	}
	present, deleted, previousOnly, foreign := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	for _, finding := range []struct{ id, campaign, run string }{{present, campaign, run}, {deleted, campaign, run}, {previousOnly, campaign, previousRun}, {foreign, otherCampaign, otherRun}} {
		if err := findings.Create(ctx, model.Finding{ID: finding.id, CampaignID: finding.campaign, RunID: finding.run, Type: model.FindingServerError, Status: model.FindingUnconfirmed, Signature: finding.id, CreatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		if _, err := database.DB.ExecContext(ctx, `INSERT INTO finding_occurrences(run_id,campaign_id,finding_id) VALUES($1,$2,$3) ON CONFLICT DO NOTHING`, finding.run, finding.campaign, finding.id); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := database.DB.ExecContext(ctx, `DELETE FROM findings WHERE id=$1`, deleted); err != nil {
		t.Fatal(err)
	}
	want := []string{present, deleted}
	slices.Sort(want)
	got, err := store.ReportRunFindingRefs(ctx, campaign, run, 65, 0)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal("deleted detail hid a retained occurrence", got, want, err)
	}
	page, err := store.ReportRunFindingRefs(ctx, campaign, run, 1, 1)
	if err != nil || !reflect.DeepEqual(page, want[1:]) {
		t.Fatal("report membership pagination changed", page, err)
	}
	// Active Triage retains its stricter extant-finding contract; reporting has
	// its own read port so the missing row cannot silently disappear there.
	live, err := store.RunFindingRefs(ctx, campaign, run, 65, 0)
	if err != nil || !reflect.DeepEqual(live, []string{present}) {
		t.Fatal("report reader changed live Triage membership", live, err)
	}
	if _, err := store.ReportRunFindingRefs(ctx, otherCampaign, run, 1, 0); !errors.Is(err, contract.ErrNotFound) {
		t.Fatal("foreign run returned report findings", err)
	}
	for _, bounds := range [][2]int{{0, 0}, {66, 0}, {1, -1}, {1, 1_000_001}} {
		if _, err := store.ReportRunFindingRefs(ctx, campaign, run, bounds[0], bounds[1]); !errors.Is(err, contract.ErrInvalid) {
			t.Fatal("invalid report membership page accepted", bounds, err)
		}
	}
}
