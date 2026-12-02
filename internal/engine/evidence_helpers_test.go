package engine

import (
	"context"
	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"time"
)

// writeArtifact snapshots finding evidence before handing it to the publisher.
func (w *caseEvidenceWriter) writeArtifact(ctx context.Context, findingID string, session model.RecordingSession, hit anomaly.AnomalyHit, mutationSeed int64, mutationOps []string, minimization ...*model.MinimizationRecord) (resultErr error) {
	// Stop cancels replay, while accepted evidence gets a bounded persistence window.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	publicationStarted := false
	defer func() {
		if resultErr != nil && !publicationStarted {
			w.publisher.failArtifact(findingID)
		}
	}()

	data, err := w.encodeArtifact(findingID, session, hit, mutationSeed, mutationOps, minimization...)
	if err != nil {
		return err
	}
	return w.publishPrepared(ctx, findingID, data, &publicationStarted)
}
