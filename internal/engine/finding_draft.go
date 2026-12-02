package engine

import (
	"context"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
)

// The index permits duplicate observation, without finding or artifact creation.
type findingIndex interface {
	ExistsBySignature(context.Context, string, string) (bool, error)
	ObserveRunFinding(context.Context, string, string, string) error
}

// Finding checks own confirmation and minimization, without task scheduling or publication.
type findingVerifier struct {
	runID           string
	campaignID      string
	baseURL         string
	triager         *triage.Triager
	replayer        SessionExecutor
	findings        findingIndex
	anomalyCfg      model.AnomalyConfig
	triageCfg       model.TriageConfig
	reqTimeoutMs    int64
	extractionRules []model.ResponseExtractionRule
	logger          zerolog.Logger
}

// findingDraft binds verified metadata to the exact evidence selected for publication.
type findingDraft struct {
	finding         model.Finding
	hit             anomaly.AnomalyHit
	artifactSession model.RecordingSession
	artifactHit     anomaly.AnomalyHit
	minimization    *model.MinimizationRecord
}

// Verification finishes before any finding or artifact receipt is inserted.
func (w *findingVerifier) prepareFinding(ctx context.Context, hit anomaly.AnomalyHit, session model.RecordingSession, results []model.ExchangeResult, ops []string) (*findingDraft, error) {
	prefix := controlledSignaturePrefix(hit.Type)
	sig := w.triager.Signature(hit)
	if prefix != "" {
		sig += prefix + "confirmed"
	}

	// A failed lookup is not a duplicate; surface it to campaign persistence handling.
	exists, err := w.findings.ExistsBySignature(ctx, w.campaignID, sig)
	if err != nil {
		return nil, err
	}
	if exists {
		return nil, w.observeFinding(ctx, sig)
	}

	// Collect controlled evidence before persistence, keeping candidate signatures separate.
	controlledConfirmed := false
	if prefix != "" {
		controlledConfirmed, err = w.confirmControlledHit(ctx, &hit, session)
		if err != nil {
			return nil, err
		}
		if !controlledConfirmed {
			sig = w.triager.Signature(hit) + prefix + "candidate"
			exists, err = w.findings.ExistsBySignature(ctx, w.campaignID, sig)
			if err != nil {
				return nil, err
			}
			if exists {
				return nil, w.observeFinding(ctx, sig)
			}
		}
	}

	// Attribute the finding to its exchange operators and shared sequence operators.
	var mutationType, mutationPayload string
	if len(ops) > 0 {
		mutationType = ops[0]
	}
	// Diff the original and mutated request of the matching exchange so the
	// payload describes the same transformation as MutationType.
	if hit.HitExchangeIndex >= 0 && hit.HitExchangeIndex < len(session.Entries) {
		mutationPayload = buildMutationPayload(hit.OriginalRequest, session.Entries[hit.HitExchangeIndex].Request, 200)
	} else {
		mutationPayload = extractMutationPayload(hit.Exchange, 200)
	}

	// For regex-match findings, replace the matching entry's response with a
	// window centered on the match offset so the actual matching substring is
	// preserved in the artifact. Without this, the default 64 KiB head
	// truncation can drop the match entirely on large bodies, leaving an
	// analyst staring at an artifact that contains none of the regex hits.
	if hit.Type == model.FindingRegexMatch && hit.HitExchangeIndex >= 0 && hit.HitExchangeIndex < len(results) && hit.HitExchangeIndex < len(session.Entries) {
		session.Entries[hit.HitExchangeIndex].Response = buildResponseDataAround(results[hit.HitExchangeIndex], hit.Details.MatchOffset)
	}

	// Snapshot the regex patterns active at finding-creation time. Storing
	// them on the finding decouples the displayed regex set from any later
	// edits to the campaign config, so analysts always see the patterns that
	// actually produced the match.
	var regexPatterns []string
	if hit.Type == model.FindingRegexMatch && len(w.anomalyCfg.RegexPatterns) > 0 {
		regexPatterns = append(regexPatterns, w.anomalyCfg.RegexPatterns...)
	}

	findingID := uuid.New().String()
	// Correlate concrete diagnostics without storing raw server text in metadata.
	if hit.HitExchangeIndex >= 0 && hit.HitExchangeIndex < len(results) && !results[hit.HitExchangeIndex].BodyTruncated && results[hit.HitExchangeIndex].Err == nil {
		hit.Details.Grouping = triage.DiagnosticGrouping(hit.ResultBody)
	}
	finding := model.Finding{
		ID:              findingID,
		CampaignID:      w.campaignID,
		RunID:           w.runID,
		Type:            hit.Type,
		Status:          model.FindingUnconfirmed,
		Signature:       sig,
		CreatedAt:       time.Now().UTC(),
		Method:          hit.Method,
		Endpoint:        hit.Endpoint,
		Details:         hit.Details,
		MutationType:    mutationType,
		MutationPayload: mutationPayload,
		MutationOps:     ops,
		RegexPatterns:   regexPatterns,
		Severity: w.triager.ScoreSeverity(
			hit.Type, hit.Endpoint, hit.Method,
			mutationType, 0.0, hit.Details.HTTPStatus,
		),
		OWASPCategory: w.triager.CategorizeFinding(
			hit.Type, mutationType, hit.ResultBody, hit.Details.HTTPStatus,
		),
	}
	if hit.Type == model.FindingTimeout && hit.Details.TimeoutEvidence != nil {
		evidence := hit.Details.TimeoutEvidence
		finding.Reproducibility = float64(evidence.MatchedRuns) / float64(evidence.Runs)
		finding.Severity = w.triager.ScoreSeverity(finding.Type, finding.Endpoint, finding.Method,
			mutationType, finding.Reproducibility, hit.Details.HTTPStatus)
	}
	if hit.Type == model.FindingServerError && hit.Details.ServerErrorEvidence != nil {
		evidence := hit.Details.ServerErrorEvidence
		finding.Reproducibility = float64(evidence.MatchedRuns) / float64(evidence.Runs)
		finding.Severity = w.triager.ScoreSeverity(finding.Type, finding.Endpoint, finding.Method, mutationType, finding.Reproducibility, hit.Details.HTTPStatus)
	}

	if evidence := hit.Details.FormalEvidence; evidence != nil {
		finding.Reproducibility = float64(evidence.MatchedRuns) / float64(evidence.Runs)
		finding.Severity = w.triager.ScoreSeverity(finding.Type, finding.Endpoint, finding.Method, mutationType, finding.Reproducibility, hit.Details.HTTPStatus)
	}

	// Controlled reduction completes before persistence: the stored flag and
	// artifact describe the same verified result, without rewriting an artifact
	// or inserting a second artifact row after the finding has been published.
	artifactSession, artifactHit := session, hit
	if anomaly.IsMLType(hit.Type) {
		finding.Severity = model.SeverityInfo
		finding.OWASPCategory = model.OWASPCatUncategorized
	}
	var minimization *model.MinimizationRecord
	if w.triageCfg.EnableMinimization && controlledConfirmed {
		artifactSession, artifactHit, minimization = w.minimizeControlled(ctx, session, hit)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if minimization != nil {
			finding.Details.Minimization = minimization.Info
			finding.Minimized = minimization.Info.Changed
		}
	}

	// Controlled confirmation, evidence and timestamps belong to the same insert.
	if controlledConfirmed {
		finding.Status = model.FindingConfirmed
	}
	if finding.Status == model.FindingConfirmed {
		now := time.Now().UTC()
		finding.ConfirmedAt = &now
	}
	return &findingDraft{finding: finding, hit: hit, artifactSession: artifactSession, artifactHit: artifactHit,
		minimization: minimization}, nil
}

func (w *findingVerifier) observeFinding(ctx context.Context, sig string) error {
	if w.runID == "" {
		return nil
	}
	return w.findings.ObserveRunFinding(ctx, w.runID, w.campaignID, sig)
}
