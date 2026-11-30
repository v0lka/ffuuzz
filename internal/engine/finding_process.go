package engine

import (
	"context"
	"errors"
	"time"

	"github.com/rs/zerolog"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
)

// Processing sequences verified metadata, counters and immutable evidence publication.
type findingProcessor struct {
	verifier  *findingVerifier
	publisher findingPublisher
	evidence  *caseEvidenceWriter
	feedback  *caseFeedback
	onError   func(error)
	logger    zerolog.Logger
}

// Publishing owns the finding receipt and evidence handoff, after verification.
func (w *findingProcessor) handleHit(ctx context.Context, hit anomaly.AnomalyHit, session model.RecordingSession, results []model.ExchangeResult, endpointPattern string, seed int64, ops []string) error {
	draft, err := w.verifier.prepareFinding(ctx, hit, session, results, ops)
	if err != nil {
		if ctx.Err() == nil {
			w.onError(err)
		}
		return err
	}
	if draft == nil {
		return nil
	}
	// Freeze payloads while replay leases are still held by the case owner.
	data, err := w.evidence.encodeArtifact(draft.finding.ID, draft.artifactSession, draft.artifactHit, seed, ops, draft.minimization)
	if err != nil {
		w.onError(err)
		return err
	}
	q := w.publisher.completions
	key := "finding:" + draft.finding.ID
	if q != nil {
		if err := q.reserve(ctx, key, len(data), "artifact:"+draft.finding.ID, w.publisher.campaignID); err != nil {
			return err
		}
	}
	finding := draft.finding
	hit = anomaly.AnomalyHit{Type: draft.hit.Type, Method: draft.hit.Method, Endpoint: draft.hit.Endpoint}
	sessionID := session.ID
	ops = append([]string(nil), ops...)
	first, credited := true, false
	var publicationErr error
	publish := func(write context.Context) error {
		var err error
		if first {
			first = false
			err = w.publisher.createFinding(write, finding)
			// Only the initial, definitely rejected insert can discard this draft.
			// A later refusal cannot disprove an earlier uncertain COMMIT.
			if errors.Is(err, model.ErrFindingRejected) || errors.Is(err, model.ErrStorageLimit) {
				if q != nil {
					q.ReleaseReservation("artifact:" + finding.ID)
				}
				return rejectedCompletion{err}
			}
		} else {
			err = w.publisher.reconcileFinding(write, finding)
		}
		if errors.Is(err, model.ErrDuplicateFinding) {
			if q != nil {
				q.ReleaseReservation("artifact:" + finding.ID)
			}
			return w.verifier.observeFinding(write, finding.Signature)
		}
		if err != nil {
			return err
		}
		// Durable counters already belong to the atomic publication acknowledgement.
		if !credited {
			credited = true
			w.feedback.recordFinding(hit, endpointPattern, sessionID, ops)
		}
		started := false
		evidenceCtx, finishEvidence := context.WithTimeout(context.WithoutCancel(write), 10*time.Second)
		defer finishEvidence()
		err = w.evidence.publishPrepared(evidenceCtx, finding.ID, data, &started)
		// Late metadata can outlive the drained per-run pipeline. Its private JSON
		// and receipt retain ownership of bounded direct filesystem publication.
		if errors.Is(err, errArtifactPipelineClosed) {
			started = true
			err = w.evidence.publisher.publishArtifact(evidenceCtx, finding.ID, data)
		}
		if err != nil {
			publicationErr = err
			if !started {
				w.evidence.publisher.failArtifact(finding.ID)
			}
			// Artifact publication owns its READY/FAILED receipt from this point.
			// Retry only that receipt, rather than rewriting a known local outcome.
			w.onError(err)
		}
		return nil
	}
	// Only immutable local persistence is retried; confirmation and minimization never repeat.
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if q != nil {
		err = q.Try(write, key, publish, nil)
	} else {
		err = publish(write)
	}
	if err != nil {
		w.onError(err)
		return err
	}

	if !credited {
		return nil
	}
	w.logger.Info().
		Str("finding_id", draft.finding.ID).
		Str("type", string(hit.Type)).
		Str("method", hit.Method).
		Str("endpoint", hit.Endpoint).
		Str("signature", draft.finding.Signature).
		Msg("new finding")
	return publicationErr
}
