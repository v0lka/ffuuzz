package triage

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"ffuuzz/internal/model"
)

type evidenceProvider struct {
	request LLMAnalysisRequest
	calls   int
}

func (p *evidenceProvider) AnalyzeFinding(_ context.Context, request LLMAnalysisRequest) (*model.LLMAnalysis, error) {
	p.request = request
	p.calls++
	return &model.LLMAnalysis{}, nil
}
func (*evidenceProvider) GenerateDescription(context.Context, LLMDescriptionRequest) (string, error) {
	return "", nil
}
func (*evidenceProvider) GenerateReport(context.Context, []LLMReportInput) (string, error) {
	return "", nil
}

func TestLLMAnalysisUsesMatchedExchangeWithoutInventingBaseline(t *testing.T) {
	provider := &evidenceProvider{}
	triager := NewLLMTriager(provider, zerolog.Nop())
	index := 1
	finding := &model.Finding{Details: model.FindingDetails{HTTPStatus: 500, BaselineStatus: 201}}
	payload := &model.ArtifactPayload{MatchedExchangeIndex: &index, Session: model.RecordingSession{Entries: []model.Exchange{
		{Response: model.ResponseData{Status: 302, BodyB64: base64.StdEncoding.EncodeToString([]byte("login"))}},
		{Response: model.ResponseData{Status: 500, BodyB64: base64.StdEncoding.EncodeToString([]byte("SQL syntax PRIVATE_FAILURE"))}},
		{Response: model.ResponseData{Status: 200, BodyB64: base64.StdEncoding.EncodeToString([]byte("cleanup"))}},
	}}}
	if _, err := triager.AnalyzeFinding(context.Background(), finding, payload); err != nil {
		t.Fatal(err)
	}
	if provider.request.BaselineStatus != 0 || provider.request.ResponseSnippet != "sql syntax" || provider.request.Evidence.CandidateResponse.ExchangeIndex != 1 {
		t.Fatalf("wrong evidence: %+v", provider.request)
	}
	finding.Details.BaselineStatus = 0
	payload.Session.Entries[1].Response.BodyB64 = base64.StdEncoding.EncodeToString([]byte(strings.Repeat("A", 10000)))
	if _, err := triager.AnalyzeFinding(context.Background(), finding, payload); err != nil {
		t.Fatal(err)
	}
	if provider.request.BaselineStatus != 0 || provider.request.ResponseSnippet != "" || provider.request.Evidence.CandidateResponse.Body.CapturedBytes != 10000 {
		t.Fatalf("invented baseline or unbounded snippet: status=%d bytes=%d", provider.request.BaselineStatus, len(provider.request.ResponseSnippet))
	}
	index = 99
	if _, err := triager.AnalyzeFinding(context.Background(), finding, payload); !errors.Is(err, ErrInsufficientEvidence) || provider.calls != 2 {
		t.Fatal("invalid evidence index must not call a provider", err, provider.calls)
	}
}
