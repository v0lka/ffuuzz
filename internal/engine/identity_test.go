package engine

import (
	"context"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"ffuuzz/internal/model"
)

// Direct engine callers and boundary adapters address the same active UUID.
func TestEngineStopNormalizesUUIDAliases(t *testing.T) {
	const id = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	for _, alias := range []string{strings.ToUpper(id), "urn:uuid:" + id, "{" + id + "}", strings.ReplaceAll(id, "-", "")} {
		t.Run(alias, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			store := &mockCampaignStore{updateStatusFn: func(_ context.Context, got string, _, _ model.CampaignStatus) (bool, error) {
				if got != id || ctx.Err() == nil {
					t.Fatal("storage received another identity or preceded cancellation", got, ctx.Err())
				}
				return true, nil
			}}
			e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, nil, "", zerolog.Nop())
			e.running[id] = &campaignRuntime{cancel: func(error) { cancel() }}
			if !e.IsRunning(alias) {
				t.Fatal("UUID alias lost the active campaign")
			}
			if err := e.StopCampaign(context.Background(), alias); err != nil || ctx.Err() == nil {
				t.Fatal("UUID alias did not cancel the campaign", err)
			}
		})
	}
}

// Bad selections must fail before state writes, corpus loading or worker admission.
func TestEngineRejectsInvalidOperatorBeforeStartup(t *testing.T) {
	store := &mockCampaignStore{updateStatusFn: func(context.Context, string, model.CampaignStatus, model.CampaignStatus) (bool, error) {
		t.Fatal("invalid operator reached campaign storage")
		return false, nil
	}}
	e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, nil, "", zerolog.Nop())
	campaign := &model.Campaign{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", Status: model.CampaignCreated,
		Config: model.CampaignConfig{Mutations: model.MutationConfig{PathQuery: true, URI: []string{"not_a_real_operator"}}}}
	if err := e.StartCampaign(context.Background(), campaign); err == nil || e.IsRunning(campaign.ID) {
		t.Fatal("invalid operator entered the campaign runtime", err)
	}
}
