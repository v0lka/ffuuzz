package db

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

func TestLiveSharedCampaignCreation(t *testing.T) {
	d := performanceDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	store := NewCampaignStore(d.DB, zerolog.Nop())
	s := operations.NewEphemeral(operations.Config{Campaigns: store, Recordings: NewRecordingStore(d.DB, zerolog.Nop())})
	defer func() { _ = s.Close(context.Background()) }()
	// Exercise the same durable acceptance path used by both REST and MCP.
	awaitCreation := func(receipt *operations.Operation, err error) (*model.Campaign, error) {
		if err != nil {
			return nil, err
		}
		for receipt.Status == "QUEUED" || receipt.Status == "RUNNING" {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(time.Millisecond):
			}
			receipt, err = s.Operation(ctx, receipt.ID)
			if err != nil {
				return nil, err
			}
		}
		if receipt.Status != "COMPLETED" {
			return nil, operations.Fail(receipt.ErrorCode, "creation failed", operations.KindInvalid)
		}
		return store.GetByID(ctx, receipt.ResourceID)
	}
	host := uuid.NewString() + ".create.invalid"
	literal, wildcard := uuid.NewString(), uuid.NewString()
	for id, path := range map[string]string{literal: `/a_%\/one`, wildcard: "/abXYZ/two"} {
		if _, err := d.DB.ExecContext(ctx, "INSERT INTO recordings(id,schema_version,created_at,target_scheme,target_host,target_port,target_path,entry_count) VALUES($1,1,now(),'https',$2,8443,$3,0)", id, host, path); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = d.DB.Exec("DELETE FROM recordings WHERE target_host=$1", host) })
	quick, err := awaitCreation(s.SubmitQuickCampaignCreate(ctx, operations.QuickCreateCampaignAction{RequestKey: uuid.NewString(), Name: "quick-" + host, Filter: operations.CampaignRecordingFilter{Scheme: "https", Host: host, Port: 8443, PathPrefix: `/a_%\`}}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec("DELETE FROM campaigns WHERE id=$1", quick.ID) })
	fromFilter, err := store.GetByID(ctx, quick.ID)
	if err != nil || fromFilter == nil {
		t.Fatal(fromFilter, err)
	}
	if !reflect.DeepEqual(fromFilter.RecordingIDs, []string{literal}) {
		t.Fatalf("filter treated literal characters as wildcards: %v", fromFilter.RecordingIDs)
	}
	explicit, err := awaitCreation(s.SubmitCampaignCreate(ctx, operations.CreateCampaignAction{RequestKey: uuid.NewString(), Name: "explicit-" + host, RecordingIDs: []string{literal}, Config: fromFilter.Config}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec("DELETE FROM campaigns WHERE id=$1", explicit.ID) })
	fromIDs, err := store.GetByID(ctx, explicit.ID)
	if err != nil || fromIDs == nil {
		t.Fatal(fromIDs, err)
	}
	if !reflect.DeepEqual(fromFilter.Config, fromIDs.Config) || !reflect.DeepEqual(fromFilter.RecordingIDs, fromIDs.RecordingIDs) || fromFilter.Status != model.CampaignCreated || fromIDs.Status != model.CampaignCreated {
		t.Fatalf("creation modes diverged: %+v %+v", fromFilter, fromIDs)
	}
	// Duplicate explicit links roll the new campaign back even after the first insert.
	invalid := model.Campaign{ID: uuid.NewString(), Name: "rollback-" + host, Status: model.CampaignCreated, CreatedAt: time.Now(), UpdatedAt: time.Now(), RecordingIDs: []string{literal, literal}, Config: fromIDs.Config}
	if err := store.Create(ctx, invalid); err == nil {
		t.Fatal("duplicate links accepted")
	}
	absent, err := store.GetByID(ctx, invalid.ID)
	if err != nil || absent != nil {
		t.Fatal("partial explicit campaign survived", absent, err)
	}
	emptyName := "no-match-" + host
	if _, err := awaitCreation(s.SubmitQuickCampaignCreate(ctx, operations.QuickCreateCampaignAction{RequestKey: uuid.NewString(), Name: emptyName, Filter: operations.CampaignRecordingFilter{Scheme: "https", Host: host, Port: 8443, PathPrefix: "/missing"}})); err == nil || operations.PublicError(err).Code != "NO_RECORDINGS" {
		t.Fatal(err)
	}
	var count int
	if err := d.DB.GetContext(ctx, &count, "SELECT count(*) FROM campaigns WHERE name=$1", emptyName); err != nil || count != 0 {
		t.Fatal("empty filtered campaign survived", count, err)
	}
	// A direct store call exposes a stable sentinel for wrapped application errors.
	invalid.ID = uuid.NewString()
	if _, err := store.CreateWithFilter(ctx, invalid, "https", host, 8443, "/missing"); !errors.Is(err, model.ErrNoMatchingRecordings) {
		t.Fatal(err)
	}
}
