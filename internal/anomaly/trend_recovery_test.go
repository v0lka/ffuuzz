package anomaly

import (
	"testing"

	"ffuuzz/internal/model"
)

func TestUnhealthyWarmupCanRecoverWithHealthyControls(t *testing.T) {
	tracker := NewControlTrendTracker(model.ControlTrends{})
	for range trendWarmup {
		tracker.Observe("scope", trendResult(900, 503))
	}
	if tracker.Snapshot().Scopes[0].Phase != "unavailable" {
		t.Fatal("failed warmup produced a baseline")
	}
	for range trendWarmup {
		tracker.Observe("scope", trendResult(10, 200))
	}
	s := tracker.Snapshot()
	if s.Scopes[0].Phase != "monitoring" || s.Scopes[0].BaselineMs != 10 || s.Observations != 2*trendWarmup {
		t.Fatal("recovered controls did not establish a fresh baseline", s)
	}
}
