package operations

import (
	"context"

	"ffuuzz/internal/model"
)

// Analysis prepares evidence before invoking a frozen backend.
func (s *AnalysisService) AnalyzeFinding(ctx context.Context, id string) (*model.LLMAnalysis, error) {
	f, err := s.findings.Finding(ctx, id)
	if err != nil {
		return nil, err
	}
	backend, accepted := ctx.Value(acceptedAnalysisBackendKey{}).(frozenAnalysisBackend)
	if !accepted {
		a, _, err := s.campaignLLMBackend(ctx, f.CampaignID)
		if err != nil {
			return nil, err
		}
		backend = freezeAnalyzer(a, f.CampaignID)
	}
	if backend.campaign != f.CampaignID {
		return nil, Fail("INVALID_SELECTION", "finding does not belong to accepted campaign", KindUnprocessable)
	}
	if backend.Analyzer == nil {
		return nil, Fail("LLM_DISABLED", "LLM analysis is not configured", KindUnavailable)
	}
	ctx = context.WithValue(ctx, acceptedAnalysisBackendKey{}, backend)
	return s.runAnalysis(ctx, f, func(ctx context.Context) (*model.FindingEvidence, error) {
		return s.findings.findingEvidence(ctx, f)
	})
}

func (s *AnalysisService) Analyze(ctx context.Context, id string) (string, error) {
	_, err := s.AnalyzeFinding(ctx, id)
	return id, err
}
