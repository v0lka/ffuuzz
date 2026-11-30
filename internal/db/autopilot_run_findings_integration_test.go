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

func TestLiveRunFindingRefsUseExactAssociationsIncludingHistoricalFinding(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	store := NewCampaignStore(d.DB, zerolog.Nop())
	findings := d.NewFindingStore(zerolog.Nop())
	campaignIDs := []string{uuid.NewString(), uuid.NewString()}
	for _, id := range campaignIDs {
		campaign := model.Campaign{ID: id, Name: "exact run finding references", Status: model.CampaignCreated, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(), RecordingIDs: []string{}, Config: model.CampaignConfig{Limits: model.CampaignLimits{Workers: 1, MaxTests: 1, ReqTimeoutMs: 1000}}}
		if err := store.Create(ctx, campaign); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if _, err := d.DB.Exec("DELETE FROM findings WHERE campaign_id=$1", id); err != nil {
				t.Error(err)
			}
			if _, err := d.DB.Exec("DELETE FROM campaigns WHERE id=$1", id); err != nil {
				t.Error(err)
			}
		})
	}
	start := func(campaignID string) model.CampaignRun {
		t.Helper()
		campaign, err := store.GetByID(ctx, campaignID)
		if err != nil {
			t.Fatal(err)
		}
		run := model.CampaignRun{ID: uuid.NewString(), CampaignID: campaignID, CreatedAt: time.Now().UTC(), Seed: 1, ConfigVersion: model.CampaignRunConfigVersion, AlgorithmVersion: model.CampaignRunAlgorithmVersion, Config: campaign.Config, RecordingIDs: []string{}}
		if err := store.BeginRun(ctx, campaign, run); err != nil {
			t.Fatal(err)
		}
		if ok, err := store.UpdateStatus(ctx, campaignID, model.CampaignStarting, model.CampaignRunning); err != nil || !ok {
			t.Fatal(ok, err)
		}
		return run
	}
	create := func(campaignID, signature string) string {
		t.Helper()
		finding := model.Finding{ID: uuid.NewString(), CampaignID: campaignID, Type: model.FindingRegexMatch, Status: model.FindingUnconfirmed, Signature: signature, CreatedAt: time.Now().UTC(), Method: "GET", Endpoint: "/fixture"}
		if err := findings.Create(ctx, finding); err != nil {
			t.Fatal(err)
		}
		return finding.ID
	}
	finish := func(run model.CampaignRun) {
		t.Helper()
		if err := store.CompleteRun(ctx, run.ID, model.CampaignFinished, model.ExecutionStats{Available: true}, string(model.RunCompleted)); err != nil {
			t.Fatal(err)
		}
	}
	first := start(campaignIDs[0])
	historical := create(campaignIDs[0], "historical-observed-again")
	firstOnly := create(campaignIDs[0], "first-run-only")
	finish(first)
	second := start(campaignIDs[0])
	current := create(campaignIDs[0], "second-run-new")
	if err := findings.ObserveRunFinding(ctx, second.ID, campaignIDs[0], "historical-observed-again"); err != nil {
		t.Fatal(err)
	}
	other := start(campaignIDs[1])
	otherFinding := create(campaignIDs[1], "foreign-campaign")
	finish(other)
	finish(second)
	refs, err := store.RunFindingRefs(ctx, campaignIDs[0], second.ID, 65, 0)
	wanted := []string{historical, current}
	slices.Sort(wanted)
	if err != nil || !reflect.DeepEqual(refs, wanted) || slices.Contains(refs, firstOnly) || slices.Contains(refs, otherFinding) {
		t.Fatal("exact run findings were replaced by campaign/latest or discovery run", refs, err)
	}
	if err := store.VerifyRunFindingRefs(ctx, campaignIDs[0], second.ID, []string{historical, current}); err != nil {
		t.Fatal("exact-run verifier rejected a historical finding observed in this run", err)
	}
	for _, ref := range []string{firstOnly, otherFinding} {
		if err := store.VerifyRunFindingRefs(ctx, campaignIDs[0], second.ID, []string{historical, ref}); !errors.Is(err, contract.ErrPermission) {
			t.Fatal("exact-run verifier accepted a prior-only or foreign finding", ref, err)
		}
	}
	if err := store.VerifyRunFindingRefs(ctx, campaignIDs[0], second.ID, []string{historical, historical}); !errors.Is(err, contract.ErrInvalid) {
		t.Fatal("duplicate finding identities accepted", err)
	}
	if err := store.VerifyRunFindingRefs(ctx, campaignIDs[0], second.ID, []string{}); err != nil {
		t.Fatal("zero findings could not be verified", err)
	}
	page, err := store.RunFindingRefs(ctx, campaignIDs[0], second.ID, 1, 1)
	if err != nil || !reflect.DeepEqual(page, wanted[1:]) {
		t.Fatal("run finding pagination was unstable", page, err)
	}
	var discoveryRun string
	if err := d.DB.GetContext(ctx, &discoveryRun, "SELECT run_id FROM findings WHERE id=$1", historical); err != nil || discoveryRun != first.ID {
		t.Fatal("repeated observation rewrote discovery identity", discoveryRun, err)
	}
	if _, err := store.RunFindingRefs(ctx, campaignIDs[1], second.ID, 1, 0); !errors.Is(err, contract.ErrNotFound) {
		t.Fatal("foreign run returned findings", err)
	}
	for _, bounds := range [][2]int{{0, 0}, {66, 0}, {1, -1}, {1, 1_000_001}} {
		if _, err := store.RunFindingRefs(ctx, campaignIDs[0], second.ID, bounds[0], bounds[1]); !errors.Is(err, contract.ErrInvalid) {
			t.Fatal("invalid run finding page accepted", bounds, err)
		}
	}
}
