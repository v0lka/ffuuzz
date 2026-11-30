package engine

import (
	"context"
	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
)

// Bounded primary-store batches avoid starvation behind already grouped rows.
type PendingGroupingStore interface {
	ListUngroupedConfirmed(context.Context, string, int) ([]model.Finding, error)
	UpdateFindingGroups(context.Context, map[string]string) error
}

func GroupPendingFindings(ctx context.Context, store PendingGroupingStore, campaignID string) (int, error) {
	rows, err := store.ListUngroupedConfirmed(ctx, campaignID, 500)
	if err != nil {
		return 0, err
	}
	assignments := make(map[string]string, len(rows))
	for _, f := range rows {
		assignments[f.ID] = triage.FindingGroupID(f)
	}
	if err := store.UpdateFindingGroups(ctx, assignments); err != nil {
		return 0, err
	}
	return len(rows), nil
}
