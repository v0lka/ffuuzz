package api

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/config"
	"ffuuzz/internal/llm"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

// This opt-in workflow uses synthetic evidence, a dedicated database and one local model.
func TestLiveLocalLLMRESTPersistence(t *testing.T) {
	if os.Getenv("FFUUZZ_LIVE_LLM_TEST") != "1" {
		t.Skip("set FFUUZZ_LIVE_LLM_TEST=1 for explicit local model acceptance")
	}
	base, name := os.Getenv("FFUUZZ_LIVE_LLM_BASE_URL"), os.Getenv("FFUUZZ_LIVE_LLM_MODEL")
	if base == "" || name != "openai/gpt-oss-20b" {
		t.Fatal("acceptance requires an explicit local endpoint and openai/gpt-oss-20b")
	}
	p, err := llm.NewProvider(config.LLMConfig{Enabled: true, Model: name, BaseURL: base,
		APIKey: "lm-studio", ResponseFormat: "text", Timeout: 2 * time.Minute, MaxTokens: 4096}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}

	// The real REST analysis must persist its evidence and retain formal finding fields.
	f := newRootCauseAcceptance(t, p)
	w := f.request(t, "POST", "findings/"+f.finding+"/analyze", nil)
	var analysis model.LLMAnalysis
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &analysis) != nil || analysis.RootCause == nil || analysis.RootCause.Category != model.RootCauseDatabaseError || !analysis.RootCause.Advisory {
		t.Fatal("local model REST analysis failed", w.Code)
	}
	ctx := context.Background()
	runs, err := f.history.ListAnalyses(ctx, f.finding, 50, 0)
	if err != nil || len(runs) != 1 || runs[0].Status != "succeeded" || runs[0].ModelUsed != "openai/"+name {
		t.Fatal("local model analysis lost durable provenance", err)
	}
	retained, err := f.service.AnalysisInput(ctx, f.finding, runs[0].ID)
	if err != nil || len(retained.Input) == 0 || strings.Contains(string(retained.Input), "PRIVATE_") {
		t.Fatal("local model analysis lost its redacted input", err)
	}
	finding, err := f.service.Finding(ctx, f.finding)
	if err != nil || finding.Status != model.FindingConfirmed || finding.Severity != model.SeverityHigh {
		t.Fatal("model advice changed formal finding fields", err)
	}

	// A real generated report is saved once and an identical request reads the receipt.
	r := newReportAcceptance(t, p)
	path := "campaigns/" + r.campaign + "/llm-reports"
	accepted := decodeReport(t, r.request(t, "POST", path, "live-local-report", "{}"), 202)
	deadline := time.Now().Add(2 * time.Minute)
	for {
		current := decodeReport(t, r.request(t, "GET", "llm-reports/"+accepted.ID, "", ""), 200)
		if current.Status != "queued" && current.Status != "running" {
			if current.Status != "succeeded" || current.ModelUsed != "openai/"+name || current.OutcomeUnknown || !strings.Contains(current.Content, r.finding) {
				t.Fatal("local model report failed", current.Status, current.ErrorCode)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("local model report did not finish")
		}
		time.Sleep(100 * time.Millisecond)
	}
	repeated := decodeReport(t, r.request(t, "POST", path, "live-local-report", "{}"), 202)
	if repeated.ID != accepted.ID || repeated.Status != "succeeded" {
		t.Fatal("repeated report request lost its durable result")
	}
	t.Log("local gpt-oss-20b completed REST analysis, saved evidence and report history")
}
