package engine

import (
	"context"
	"time"

	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/metrics"
)

// Counters use a bounded persistence window, without replay or evidence dependencies.
type caseAccounting struct {
	campaignID string
	campaigns  CaseStatisticsWriter
	execution  *executionTracker
}

// Preserve campaign and endpoint counters after a fully processed task.
func (w *caseAccounting) recordCompletedTask(ctx context.Context, task SeedTask) error {
	// Increment test counter. We label by HTTP method and normalised
	// endpoint. In targeted mode the planner already provides the exact key;
	// in session mode we derive the label from the first exchange so the
	// metric stays queryable rather than dropping into an empty-label
	// bucket.
	var testKey endpoint.Key
	switch {
	case !task.SessionMode && task.TargetEndpoint != (endpoint.Key{}):
		testKey = task.TargetEndpoint
	case len(task.Session.Entries) > 0:
		testKey = endpoint.KeyFromExchange(task.Session.Entries[0])
	}
	metrics.TestsTotal.WithLabelValues(testKey.Method, testKey.Path).Inc()
	if visual := w.execution.visual(); visual != nil {
		visual.test()
	}
	// A bounded final write outlives execution cancellation without additive retries.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return w.campaigns.IncrementTests(ctx, w.campaignID, 1)
}
