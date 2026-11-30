package triage

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/rs/zerolog"

	"ffuuzz/internal/model"
)

// LLMTriager orchestrates LLM-based analysis of fuzzing findings.
// It is a no-op when the provider is nil (LLM not configured).
type LLMTriager struct {
	provider LLMProvider
	logger   zerolog.Logger
}

// NewLLMTriager creates an LLMTriager. Pass nil for provider to disable LLM analysis
// (all methods become no-ops).
func NewLLMTriager(provider LLMProvider, logger zerolog.Logger) *LLMTriager {
	return &LLMTriager{provider: provider, logger: logger}
}

// A configured model tag is provenance, not a claim about immutable model bytes.
func (t *LLMTriager) AnalysisIdentity() (string, string) {
	name := "unknown"
	if p, ok := t.provider.(interface{ ModelIdentity() string }); ok {
		name = p.ModelIdentity()
	}
	h := sha256.Sum256([]byte(EvidenceSystemPrompt + AnalyzeFindingSystemPrompt))
	return name, "evidence-v3/" + hex.EncodeToString(h[:])
}

// AnalyzeFinding performs LLM-based analysis of a single finding.
// artifactPayload may be nil if no artifact is available.
func (t *LLMTriager) AnalyzeFinding(
	ctx context.Context,
	finding *model.Finding,
	artifactData *model.ArtifactPayload,
) (*model.LLMAnalysis, error) {
	if t.provider == nil {
		return nil, nil
	}
	return t.AnalyzeEvidence(ctx, BuildFindingEvidence(finding, artifactData))
}

// AnalyzeEvidence accepts only the bounded, redacted preparation contract.
// It remains a no-op without a configured provider.
func (t *LLMTriager) AnalyzeEvidence(ctx context.Context, evidence *model.FindingEvidence) (*model.LLMAnalysis, error) {
	if t.provider == nil {
		return nil, nil
	}
	if evidence == nil || evidence.State != "ready" {
		return nil, ErrInsufficientEvidence
	}
	req := LLMAnalysisRequest{
		FindingID:   evidence.FindingID,
		FindingType: string(evidence.FindingType),
		Evidence:    evidence,
	}
	if evidence.CandidateRequest != nil {
		req.Method = evidence.CandidateRequest.Method
	}
	if evidence.CandidateResponse != nil {
		req.AnomalousStatus = evidence.CandidateResponse.Status
		req.ResponseSnippet = strings.Join(evidence.CandidateResponse.Body.Diagnostics, "; ")
	}

	result, err := t.provider.AnalyzeFinding(ctx, req)
	if err != nil {
		t.logger.Warn().Err(err).Str("finding_id", evidence.FindingID).Msg("llm analysis failed")
		return nil, err
	}
	if result != nil {
		t.logger.Info().
			Str("finding_id", evidence.FindingID).
			Str("classification", result.Classification).
			Float64("confidence", result.Confidence).
			Msg("llm analysis complete")
	}
	return result, nil
}
