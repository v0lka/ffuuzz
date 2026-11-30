package operations

import (
	"context"
	"regexp"

	"ffuuzz/internal/model"
)

var llmBackendID = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,31}$`)

// The accepted pointer and identity are frozen together, before durable dispatch.
type frozenAnalysisBackend struct {
	Analyzer
	model, prompt, campaign string
}

func (f frozenAnalysisBackend) AnalysisIdentity() (string, string) { return f.model, f.prompt }

func (f frozenAnalysisBackend) AnalyzeEvidence(ctx context.Context, evidence *model.FindingEvidence) (*model.LLMAnalysis, error) {
	if identity, ok := f.Analyzer.(interface{ AnalysisIdentity() (string, string) }); ok {
		name, prompt := identity.AnalysisIdentity()
		if name != f.model || prompt != f.prompt {
			return nil, Fail("LLM_MODEL_MISMATCH", "accepted analysis backend identity changed", KindBadUpstream)
		}
	}
	a, err := f.Analyzer.AnalyzeEvidence(ctx, evidence)
	if err == nil && a != nil && f.model != "unknown" && a.ModelUsed != f.model {
		return nil, Fail("LLM_MODEL_MISMATCH", "analysis returned an unexpected model identity", KindBadUpstream)
	}
	return a, err
}

type acceptedAnalysisBackendKey struct{}

func freezeAnalyzer(a Analyzer, campaign string) frozenAnalysisBackend {
	f := frozenAnalysisBackend{Analyzer: a, model: "unknown", prompt: "unknown", campaign: campaign}
	if identity, ok := a.(interface{ AnalysisIdentity() (string, string) }); ok {
		f.model, f.prompt = identity.AnalysisIdentity()
	}
	return f
}

// MCP acceptance freezes its backend before the generic durable receipt is made.
func (s *AnalysisService) SubmitFindingAnalysis(ctx context.Context, key string, args any, findingID string) (*Operation, error) {
	if previous, err := s.coordinator.LookupRequest(ctx, key, "analyze_finding", args); err != nil || previous != nil {
		return previous, err
	}
	f, err := s.findings.Finding(ctx, findingID)
	if err != nil {
		return nil, err
	}
	a, _, err := s.campaignLLMBackend(ctx, f.CampaignID)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return nil, Fail("LLM_DISABLED", "LLM analysis is not configured", KindUnavailable)
	}
	backend := freezeAnalyzer(a, f.CampaignID)
	return s.coordinator.Submit(ctx, key, "analyze_finding", args, func(job context.Context) (string, error) {
		return s.Analyze(context.WithValue(job, acceptedAnalysisBackendKey{}, backend), findingID)
	})
}

func (s *backendRegistry) LLMBackends() []model.LLMBackendInfo {
	return append([]model.LLMBackendInfo{}, s.cfg.LLMBackends...)
}

// Resolver failures never echo the configured URL, credential or caller's ID.
func (s *backendRegistry) resolveLLMBackend(id string) (Analyzer, ReportGenerator, error) {
	if id != "" && !llmBackendID.MatchString(id) {
		return nil, nil, Fail("INVALID_LLM_BACKEND", "invalid LLM backend identifier", KindUnprocessable)
	}
	if id == "" {
		id = "default"
	}
	if s.cfg.ResolveLLM == nil {
		if id != "default" {
			return nil, nil, Fail("LLM_BACKEND_UNKNOWN", "selected LLM backend is not configured", KindUnprocessable)
		}
		return s.cfg.Analyzer, s.cfg.ReportGenerator, nil
	}
	if len(s.cfg.LLMBackends) > 0 {
		found := false
		for _, info := range s.cfg.LLMBackends {
			if info.ID != id {
				continue
			}
			found = true
			if !info.Enabled {
				return nil, nil, Fail("LLM_BACKEND_DISABLED", "selected LLM backend is disabled", KindUnavailable)
			}
			break
		}
		if !found {
			return nil, nil, Fail("LLM_BACKEND_UNKNOWN", "selected LLM backend is not configured", KindUnprocessable)
		}
	}
	a, r, err := s.cfg.ResolveLLM(id)
	if err != nil {
		return nil, nil, Fail("LLM_BACKEND_UNAVAILABLE", "selected LLM backend is unavailable", KindUnavailable)
	}
	return a, r, nil
}

func (s *AnalysisService) campaignLLMBackend(ctx context.Context, campaign string) (Analyzer, ReportGenerator, error) {
	if !s.backends.hasResolver() {
		return s.backends.resolveLLMBackend("")
	}
	c, err := s.campaigns.Campaign(ctx, campaign)
	if err != nil {
		return nil, nil, err
	}
	return s.backends.resolveLLMBackend(c.Config.LLMBackend)
}

// Ordinary campaigns may inherit a disabled default; explicit choices must exist.
func (s *backendRegistry) validateCampaignLLM(cfg model.CampaignConfig) error {
	if cfg.LLMBackend == "" && !cfg.Mutations.LLM.Enabled {
		return nil
	}
	a, _, err := s.resolveLLMBackend(cfg.LLMBackend)
	if err != nil {
		return err
	}
	if a == nil {
		return Fail("LLM_BACKEND_DISABLED", "selected LLM backend is disabled", KindUnavailable)
	}
	return nil
}

// ValidateCampaignLLMConfig performs a local profile lookup, without generation.
func (s *backendRegistry) ValidateCampaignLLMConfig(cfg model.CampaignConfig) error {
	return s.validateCampaignLLM(cfg)
}

// Backend availability stays separate from analysis history and dispatch.
func (s *backendRegistry) LLMEnabled() bool {
	if s.cfg.ResolveLLM != nil {
		for _, info := range s.cfg.LLMBackends {
			if info.Enabled {
				return true
			}
		}
	}
	return s.cfg.Analyzer != nil
}

func (s *backendRegistry) defaultAnalyzer() Analyzer { return s.cfg.Analyzer }

func (s *backendRegistry) hasResolver() bool { return s.cfg.ResolveLLM != nil }

func (s *backendRegistry) hasReportGenerator() bool { return s.cfg.ReportGenerator != nil }
