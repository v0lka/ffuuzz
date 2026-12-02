package operations

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"ffuuzz/internal/config"
	"ffuuzz/internal/llm"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// A real generator validates output capacity before SQL admission or inference.
func TestLLMReportBudgetRejectedBeforeReceipt(t *testing.T) {
	snapshot := operationReportSnapshot()
	for i := 1; i < 100; i++ {
		finding := snapshot.Findings[0]
		finding.ID = uuid.NewString()
		snapshot.Findings = append(snapshot.Findings, finding)
	}
	p, err := llm.NewProvider(config.LLMConfig{Enabled: true, Model: "openai/gpt-oss-20b"}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	store := &backendReportStore{}
	s := NewEphemeral(Config{Reports: reportStoreFunc(func(context.Context, string) (*model.CampaignReportSnapshot, error) { return &snapshot, nil }), LLMReports: store, ReportGenerator: p.(ReportGenerator)})
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	r, err := s.StartLLMReport(context.Background(), snapshot.Campaign.ID, "report-budget", model.LLMReportInput{})
	if r != nil || PublicError(err).Code != "LLM_REPORT_TOO_LARGE" || store.row.ID != "" {
		t.Fatal("oversized report created a receipt", r, err)
	}
}

// Public responses and saved history retain only finite model failure categories.
func TestLLMFailurePublicCategories(t *testing.T) {
	for _, code := range []string{"LLM_AUTH_FAILED", "LLM_RATE_LIMITED", "LLM_UNAVAILABLE", "LLM_MODEL_UNAVAILABLE", "LLM_REPORT_TOO_LARGE", "LLM_INPUT_TOO_LARGE", "LLM_REQUEST_FAILED"} {
		err := fmt.Errorf("PRIVATE_SDK_URL: %w", &model.LLMError{Code: code})
		public := PublicError(err)
		if public.Code != code || analysisFailureCode(err) != code || strings.Contains(public.Message, "PRIVATE_") {
			t.Fatal("model failure lost its safe category", public)
		}
	}
	if err := PublicError(&model.LLMError{Code: "PRIVATE_UNRECOGNIZED"}); err.Code != "OPERATION_FAILED" || strings.Contains(err.Message, "PRIVATE_") {
		t.Fatal("an unrecognized failure escaped the allowlist", err)
	}
}

// Private paths, names and artifact bodies must never enter report prompts.
func TestLLMReportProjectionAndSelection(t *testing.T) {
	id := uuid.NewString()
	snapshot := model.CampaignReportSnapshot{Campaign: model.CampaignReportInfo{Name: "PRIVATE_CAMPAIGN"}, Findings: []model.CampaignReportFinding{{ID: id, Type: "SERVER_ERROR", Severity: "HIGH", Status: "UNCONFIRMED", Endpoint: "https://USER:PRIVATE_PASSWORD@example.test/PRIVATE_ROUTE/42?secret=PRIVATE_QUERY#PRIVATE_FRAGMENT", ReproduceStatus: "FAILED", EvidenceState: "MISSING", Artifact: &model.ReportArtifact{Content: json.RawMessage(`{"body":"PRIVATE_BODY"}`)}}}}
	rows, err := llmReportInputs(snapshot, model.LLMReportInput{})
	if err != nil || len(rows) != 1 {
		t.Fatal("report projection failed", err)
	}
	b, _ := json.Marshal(rows)
	if strings.Contains(string(b), "PRIVATE_") || strings.Contains(string(b), "example.test") || rows[0].Endpoint != "parameterized" || !strings.Contains(rows[0].Description, "MISSING") {
		t.Fatal("private or missing evidence was misrepresented")
	}
	if snapshot.Findings[0].Artifact == nil {
		t.Fatal("source snapshot changed")
	}
	if _, err = llmReportInputs(snapshot, model.LLMReportInput{FindingIDs: []string{uuid.NewString()}}); PublicError(err).Code != "INVALID_SELECTION" {
		t.Fatal("foreign selection accepted")
	}
	if _, err = llmReportInputs(model.CampaignReportSnapshot{}, model.LLMReportInput{}); PublicError(err).Code != "EMPTY_SELECTION" {
		t.Fatal("empty selection accepted")
	}
	for i := 0; i < 100; i++ {
		snapshot.Findings = append(snapshot.Findings, model.CampaignReportFinding{ID: uuid.NewString()})
	}
	if _, err = llmReportInputs(snapshot, model.LLMReportInput{}); PublicError(err).Code != "REPORT_SELECTION_TOO_LARGE" {
		t.Fatal("large report silently truncated")
	}
	if rows, err = llmReportInputs(snapshot, model.LLMReportInput{FindingIDs: []string{id}}); err != nil || len(rows) != 1 {
		t.Fatal("bounded subset rejected", err)
	}
}
