package engine

import (
	"context"
	"testing"

	"ffuuzz/internal/model"
)

// Retried cancellation must not stop a later run of the same campaign.
func TestCancelRunKeepsSuccessorAlive(t *testing.T) {
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	e := &Engine{running: map[string]*campaignRuntime{"campaign": {run: &model.CampaignRun{ID: "new-run"}, cancel: cancel}}}
	e.CancelRun("campaign", "old-run")
	if ctx.Err() != nil {
		t.Fatal("late stop canceled successor")
	}
	e.CancelRun("campaign", "new-run")
	if context.Cause(ctx) != model.ErrRunUserStopped {
		t.Fatal(context.Cause(ctx))
	}
}
