package llm

import (
	"context"
	"encoding/json"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
)

type chatRequest struct {
	system, prompt string
	maxTokens      int
	analysis       bool
	// Prepared workflows may supply their own locally constructed output schema.
	outputSchema json.RawMessage
}

// The SDK adapter owns transport admission and completion checks.
type chatClient interface {
	ModelIdentity() string
	chat(context.Context, chatRequest) (string, error)
}

// One provider owns generation budgets, evidence boundaries and output validation.
type provider struct {
	chatClient
	maxTokens int
	timeout   time.Duration
}

func (p *provider) generate(ctx context.Context, req chatRequest) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, p.timeout)
	defer cancel()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if len(req.prompt) > maxPromptBytes {
		return "", &model.LLMError{Code: "LLM_INPUT_TOO_LARGE"}
	}
	return p.chat(ctx, req)
}

func (p *provider) AnalyzeFinding(ctx context.Context, req triage.LLMAnalysisRequest) (*model.LLMAnalysis, error) {
	if err := checkPromptInput(req); err != nil {
		return nil, err
	}
	content, err := p.generate(ctx, chatRequest{
		system: triage.AnalyzeFindingSystemPrompt, prompt: triage.BuildAnalyzeFindingPrompt(req),
		maxTokens: p.maxTokens, analysis: true,
	})
	if err != nil {
		return nil, err
	}
	result, err := parseAnalysisJSON(content)
	if err != nil {
		return nil, err
	}
	// A syntactically valid hypothesis must cite signals from this input.
	result.RootCause, err = triage.PrepareRootCause(result.RootCause, req.Evidence)
	if err != nil {
		return nil, err
	}
	result.ModelUsed = p.ModelIdentity()
	return result, nil
}

func (p *provider) GenerateDescription(ctx context.Context, req triage.LLMDescriptionRequest) (string, error) {
	if err := checkPromptInput(req); err != nil {
		return "", err
	}
	content, err := p.generate(ctx, chatRequest{
		system: triage.EvidenceSystemPrompt, prompt: triage.BuildDescriptionPrompt(req),
		maxTokens: min(p.maxTokens, 256),
	})
	if err != nil {
		return "", err
	}
	return checkedText(content)
}

func (p *provider) GenerateReport(ctx context.Context, findings []triage.LLMReportInput) (string, error) {
	// Models may order supplied evidence and select checks, never author new facts.
	if err := p.ValidateReportInput(findings); err != nil {
		return "", err
	}
	if len(findings) == 0 {
		return "## Executive summary\n\nNo findings were supplied.\n", nil
	}
	content, err := p.generate(ctx, chatRequest{
		system: triage.EvidenceSystemPrompt, prompt: triage.BuildReportPrompt(findings),
		maxTokens: p.maxTokens, outputSchema: json.RawMessage(reportPlanSchema),
	})
	if err != nil {
		return "", err
	}
	return renderGroundedReport(content, findings)
}
