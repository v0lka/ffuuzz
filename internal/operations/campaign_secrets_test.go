package operations

import (
	"context"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

type secretCampaignStore struct {
	editCommandStore
	config model.CampaignConfig
}

func (s *secretCampaignStore) GetByID(_ context.Context, id string) (*model.Campaign, error) {
	return &model.Campaign{ID: id, Status: model.CampaignCreated, Config: s.config}, nil
}
func (s *secretCampaignStore) Update(_ context.Context, _ string, _ time.Time, edit model.CampaignEdit) error {
	s.config = *edit.Config
	return nil
}

func TestCampaignEditorPreservesMaskedKeysAndAllowsClearing(t *testing.T) {
	store := &secretCampaignStore{config: creationConfig()}
	store.config.Mutations.AuthHMACKey, store.config.Mutations.AuthConfusionKey = "PRIVATE_HMAC", "PRIVATE_CONFUSION"
	s := NewEphemeral(Config{Campaigns: store})
	defer func() { _ = s.Close(context.Background()) }()
	draft := store.config
	draft.Mutations.AuthHMACKey, draft.Mutations.AuthConfusionKey = model.MaskedSecretValue, model.MaskedSecretValue
	if _, err := s.EditCampaign(context.Background(), canonicalCampaignID, EditCampaignInput{Config: &draft}); err != nil {
		t.Fatal(err)
	}
	if store.config.Mutations.AuthHMACKey != "PRIVATE_HMAC" || store.config.Mutations.AuthConfusionKey != "PRIVATE_CONFUSION" {
		t.Fatal("masked editor values overwrote secrets")
	}
	draft.Mutations.AuthHMACKey, draft.Mutations.AuthConfusionKey = "", ""
	if _, err := s.EditCampaign(context.Background(), canonicalCampaignID, EditCampaignInput{Config: &draft}); err != nil {
		t.Fatal(err)
	}
	if store.config.Mutations.AuthHMACKey != "" || store.config.Mutations.AuthConfusionKey != "" {
		t.Fatal("explicit clearing was ignored")
	}
}
