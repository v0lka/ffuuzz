package engine

import (
	"context"
	"github.com/rs/zerolog"
)

// Final grouping and periodic grouping share one bounded storage capability.
func groupCampaignFindings(ctx context.Context, campaignID string, store PendingGroupingStore, logger zerolog.Logger) {
	for ctx.Err() == nil {
		n, err := GroupPendingFindings(ctx, store, campaignID)
		if err != nil {
			logger.Warn().Err(err).Msg("grouping batch failed")
			return
		}
		if n < 500 {
			return
		}
	}
}
