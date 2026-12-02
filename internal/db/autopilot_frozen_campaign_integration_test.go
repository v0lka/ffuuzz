package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

func TestLiveControlledRunKeepsDeletedRecordingIdentityAndSourceOrder(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	store := NewCampaignStore(d.DB, zerolog.Nop())
	recordings := NewRecordingStore(d.DB, zerolog.Nop())
	selected := []string{uuid.NewString(), uuid.NewString()}
	slices.Sort(selected)
	slices.Reverse(selected)
	campaign := model.Campaign{ID: uuid.NewString(), Name: "frozen source deletion", Status: model.CampaignCreated, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(), RecordingIDs: []string{}, Config: model.CampaignConfig{Target: model.TargetURL{BaseURL: "http://frozen.fixture.invalid"}, Limits: model.CampaignLimits{Workers: 1, RPS: 1, MaxTests: 1, ReqTimeoutMs: 1000, SequenceShare: 0}}}
	if err := store.Create(ctx, campaign); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := d.DB.Exec("DELETE FROM campaigns WHERE id=$1", campaign.ID); err != nil {
			t.Error(err)
		}
		for _, id := range selected {
			if _, err := d.DB.Exec("DELETE FROM recordings WHERE id=$1", id); err != nil {
				t.Error(err)
			}
		}
	})
	for _, id := range selected {
		session := model.RecordingSession{ID: id, SchemaVersion: 1, CreatedAt: time.Now().UTC(), Kind: model.RecordingIndependent, Target: model.TargetInfo{Scheme: "http", Host: "frozen.fixture.invalid", Port: 80}, EntryCount: 1, Entries: []model.Exchange{{RequestID: "not-a-storage-identity", StartedAt: time.Now().UTC(), Request: model.RequestData{Method: "GET", Path: "/original"}, Response: model.ResponseData{Status: 200}}}}
		if inserted, err := recordings.Upsert(ctx, session); err != nil || !inserted {
			t.Fatal(inserted, err)
		}
		// The task already retained its private bytes. A source recording is
		// now removable because this campaign has no mutable recording links.
		if deleted, err := recordings.Delete(ctx, id); err != nil || !deleted {
			t.Fatal("source deletion was blocked by controlled campaign", deleted, err)
		}
	}
	fresh, err := store.GetByID(ctx, campaign.ID)
	if err != nil || len(fresh.RecordingIDs) != 0 {
		t.Fatal(fresh, err)
	}
	raw, err := json.Marshal(fresh.Config)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(raw)
	frozen := model.FrozenCampaignInput{CampaignID: campaign.ID, ConfigSHA256: hex.EncodeToString(digest[:]), RecordingIDs: append([]string(nil), selected...), Targets: []model.FrozenMutationTarget{{RecordingID: selected[0], ExchangeIndex: 0}}, Read: func(context.Context, func(model.RecordingSession) error) error { return nil }}
	run := model.CampaignRun{ID: uuid.NewString(), CampaignID: campaign.ID, CreatedAt: time.Now().UTC(), Seed: 17, ConfigVersion: model.CampaignRunConfigVersion, AlgorithmVersion: model.FrozenCampaignRunAlgorithmVersion, Config: fresh.Config, RecordingIDs: append([]string(nil), selected...)}
	for _, scenario := range []string{"missing_binding", "wrong_campaign", "ordinary_algorithm", "changed_config"} {
		bound, candidate := frozen, run
		candidate.ID = uuid.NewString()
		callCtx := model.WithFrozenCampaignInput(ctx, bound)
		switch scenario {
		case "missing_binding":
			callCtx = ctx
		case "wrong_campaign":
			bound.CampaignID = uuid.NewString()
			callCtx = model.WithFrozenCampaignInput(ctx, bound)
		case "ordinary_algorithm":
			candidate.AlgorithmVersion = model.CampaignRunAlgorithmVersion
		case "changed_config":
			candidate.Config.Limits.MaxTests++
		}
		if err := store.BeginRun(callCtx, fresh, candidate); !errors.Is(err, model.ErrCampaignNotEditable) {
			t.Fatal("invalid controlled binding reached history", scenario, err)
		}
	}
	if err := store.BeginRun(model.WithFrozenCampaignInput(ctx, frozen), fresh, run); err != nil {
		t.Fatal("deleted source prevented immutable controlled run", err)
	}
	var saved []byte
	if err := d.DB.GetContext(ctx, &saved, "SELECT recording_ids FROM campaign_runs WHERE id=$1", run.ID); err != nil {
		t.Fatal(err)
	}
	var ids []string
	if json.Unmarshal(saved, &ids) != nil || !reflect.DeepEqual(ids, selected) {
		t.Fatal("source order changed while reserving run", string(saved), selected)
	}
	var linked int
	if err := d.DB.GetContext(ctx, &linked, "SELECT count(*) FROM campaign_recordings WHERE campaign_id=$1", campaign.ID); err != nil || linked != 0 {
		t.Fatal("controlled run recreated mutable source links", linked, err)
	}
	if _, err := d.DB.ExecContext(ctx, "UPDATE campaign_runs SET recording_ids='[]'::jsonb WHERE id=$1", run.ID); err == nil {
		t.Fatal("retained source identity was mutable")
	}
}
