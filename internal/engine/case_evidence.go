package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/model"
)

// Evidence serialization owns a frozen criterion and publication ports, without replay.
type caseEvidenceWriter struct {
	runID           string
	campaignID      string
	baseURL         string
	anomalyCfg      model.AnomalyConfig
	extractionRules []model.ResponseExtractionRule
	ml              *mlRuntime
	publication     *artifactPipeline
	publisher       *artifactPublisher
}

// Encoding finishes before the first SQL write, freezing evidence for uncertain commits.
func (w *caseEvidenceWriter) encodeArtifact(findingID string, session model.RecordingSession, hit anomaly.AnomalyHit, mutationSeed int64, mutationOps []string, minimization ...*model.MinimizationRecord) ([]byte, error) {
	// Pin the matched exchange index in the artifact so analysts can jump
	// straight to the request/response that triggered the anomaly without
	// scanning every entry. The flat MutationOps list remains for backward
	// compatibility, while OperatorsByExchange records the per-exchange
	// breakdown that proves *which* exchange got which operators.
	var matchedIdx *int
	if hit.HitExchangeIndex >= 0 && hit.HitExchangeIndex < len(session.Entries) {
		idx := hit.HitExchangeIndex
		matchedIdx = &idx
	}

	payload := model.ArtifactPayload{
		FindingID:  findingID,
		CampaignID: w.campaignID,
		RunID:      w.runID,
		Target:     model.TargetURL{BaseURL: w.baseURL},
		FailureCriterion: model.FailureCriterion{
			Type:                hit.Type,
			RuleID:              hit.Details.RuleID,
			TimeoutMs:           hit.Details.TimeoutMs,
			TimeoutPhase:        hit.Details.TimeoutPhase,
			TimeoutEvidence:     hit.Details.TimeoutEvidence,
			HTTPStatus:          hit.Details.HTTPStatus,
			ServerErrorEvidence: hit.Details.ServerErrorEvidence,
		},
		Session:              session,
		MutationSeed:         mutationSeed,
		MutationOps:          mutationOps,
		OperatorsByExchange:  hit.OpsByExchange,
		MutationTrace:        hit.MutationTrace,
		MatchedExchangeIndex: matchedIdx,
		SequenceCriterion:    hit.SequenceCriterion,
	}
	if len(minimization) > 0 {
		payload.Minimization = minimization[0]
	}
	// Private clean inputs make later reproduction independent of campaign edits.
	if anomaly.IsMLType(hit.Type) && hit.ControlSession != nil && hit.Details.ML != nil && w.ml != nil {
		payload.MLScore = model.SafeMLScore(hit.Details.ML)
		payload.ML = &model.MLCriterion{Config: w.ml.cfg, Control: *hit.ControlSession, ControlIndex: hit.HitExchangeIndex, StopRedirect: w.anomalyCfg.DetectRedirects, MaxAgeSeconds: int(w.ml.age / time.Second), Score: *hit.Details.ML}
		payload.ML.Rules = artifactExtractionRules(w.extractionRules)
	}

	if hit.Type == model.FindingTimeout {
		payload.TimeoutControlSession = hit.ControlSession
		payload.TimeoutExtractionRules = artifactExtractionRules(w.extractionRules)
	}
	if hit.Type == model.FindingServerError {
		payload.ServerErrorControlSession = hit.ControlSession
		payload.ServerErrorExtractionRules = artifactExtractionRules(w.extractionRules)
	}
	if anomaly.IsFormalType(hit.Type) {
		payload.FormalControlSession = hit.ControlSession
		details := hit.Details
		payload.FailureCriterion.FormalDetails = &details
		cfg := w.anomalyCfg
		payload.FormalAnomalyConfig = &cfg
		payload.FormalExtractionRules = artifactExtractionRules(w.extractionRules)
	}

	// Compact JSON avoids a second large formatting buffer for every artifact.
	// Readers parse the same fields; size and digest receipts describe these bytes.
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	if len(data) > artifactio.MaxBytes {
		return nil, fmt.Errorf("artifact exceeds size limit")
	}
	return data, nil
}

func (w *caseEvidenceWriter) publishPrepared(ctx context.Context, findingID string, data []byte, publicationStarted *bool) error {
	// JSON owns its bytes before transfer: queued evidence cannot alias a
	// borrowed corpus, mutable hit, response buffer or later minimization.
	if w.publication != nil {
		return w.publication.Submit(ctx, findingID, data)
	}
	*publicationStarted = true
	return w.publisher.publishArtifact(ctx, findingID, data)
}
