package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
)

type reportBudgetClient struct {
	calls int
	plan  string
}

func (c *reportBudgetClient) ModelIdentity() string { return "fixture/report" }
func (c *reportBudgetClient) chat(context.Context, chatRequest) (string, error) {
	c.calls++
	return c.plan, nil
}

// The old 100-finding input fit admission but failed only after model inference.
func TestReportBudgetRejectsBeforeInferenceAndAcceptsBoundedSubset(t *testing.T) {
	inputs := make([]triage.LLMReportInput, 100)
	ids := make([]string, len(inputs))
	for i := range inputs {
		ids[i] = fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
		inputs[i] = triage.LLMReportInput{ID: ids[i], Endpoint: "parameterized", Type: "SERVER_ERROR", Severity: "HIGH",
			Description: "Formal status: UNCONFIRMED; reproduction status: not_run; reproduction runs: 0; reproducibility: 0.0000; minimized: false; evidence state: ready; metadata truncated: false. Raw request/response and vulnerability cause are not supplied."}
	}
	data, _ := json.Marshal(inputs)
	if len(data) > 60<<10 {
		t.Fatal("regression fixture no longer fits report input admission")
	}
	client := &reportBudgetClient{}
	p := &provider{chatClient: client}
	text, err := p.GenerateReport(context.Background(), inputs)
	var failure *model.LLMError
	if !errors.As(err, &failure) || failure.Code != "LLM_REPORT_TOO_LARGE" || text != "" || client.calls != 0 {
		t.Fatal("oversized rendering was not rejected before inference", err, client.calls)
	}
	// A smaller selection retains every supplied observation without clipping.
	plan, _ := json.Marshal(map[string]any{"finding_order": ids[:40], "next_steps": []any{}})
	client.plan = string(plan)
	p.timeout = time.Second
	text, err = p.GenerateReport(context.Background(), inputs[:40])
	if err != nil || len(text) > maxTextBytes || client.calls != 1 {
		t.Fatal("bounded selection failed", err, client.calls)
	}
	for _, finding := range inputs[:40] {
		if !strings.Contains(text, finding.ID) || !strings.Contains(text, strings.ReplaceAll(finding.Description, "_", `\_`)) {
			t.Fatal("report silently omitted supplied metadata")
		}
	}
}

// Markdown escaping and the longest allowed next step count toward admission.
func TestReportBudgetBoundsEveryPermittedRendering(t *testing.T) {
	p := &provider{}
	inputs := []triage.LLMReportInput{{ID: "f1", Description: strings.Repeat("*", maxTextBytes/2)}}
	if err := p.ValidateReportInput(inputs); err == nil {
		t.Fatal("escaping expansion escaped the report budget")
	}
	inputs[0].Description = ""
	for p.ValidateReportInput(inputs) == nil {
		inputs[0].Description += strings.Repeat("x", 100)
	}
	inputs[0].Description = inputs[0].Description[:len(inputs[0].Description)-100]
	for action := range reportActions {
		plan, _ := json.Marshal(map[string]any{"finding_order": []string{"f1"}, "next_steps": []any{map[string]string{"finding_id": "f1", "action": action}}})
		if _, err := renderGroundedReport(string(plan), inputs); err != nil {
			t.Fatalf("an admitted report failed for action %q: %v", action, err)
		}
	}
}

// Even plausible prose or extra fields must fail instead of becoming report facts.
func TestGroundedReportRejectsUnsupportedClaims(t *testing.T) {
	input := []triage.LLMReportInput{{ID: "f1", Severity: "HIGH", Classification: "Unconfirmed Indicator"}}
	for _, plan := range []string{
		`An observed stack trace confirms an error`,
		`{"finding_order":["f1"],"next_steps":[],"summary":"stack traces and query logs were observed"}`,
		`{"finding_order":["invented"],"next_steps":[]}`,
		`{"finding_order":[],"next_steps":[]}`,
		`{"finding_order":["f1","f1"],"next_steps":[]}`,
		`{"finding_order":["f1"],"next_steps":[{"finding_id":"f1","action":"confirmed_rce"}]}`,
		`{"finding_order":["f1"],"next_steps":[{"finding_id":"invented","action":"manual_review"}]}`,
		`{"finding_order":["f1"],"next_steps":[{"finding_id":"f1","action":"manual_review","author":"Security Advisory Team"}]}`,
		`{"finding_order":["f1"],"finding_order":["f1"],"next_steps":[]}`,
		`{"finding_order":["f1"],"next_steps":null}`,
	} {
		if text, err := renderGroundedReport(plan, input); err == nil || text != "" {
			t.Fatal("unsupported report was published")
		}
	}
}

// Render the original metadata literally, preserving uncertainty and model ordering.
func TestGroundedReportPreservesInputsAndEscapesMetadata(t *testing.T) {
	input := []triage.LLMReportInput{
		{ID: "f1", Severity: "HIGH", Classification: "Unconfirmed Indicator", Description: "A database diagnostic was observed; causality was not established."},
		{ID: "f2", Severity: "LOW", Description: "<script>bad()</script>\n# invented heading"},
	}
	text, err := renderGroundedReport(`{"finding_order":["f2","f1"],"next_steps":[{"finding_id":"f1","action":"verify_reproduction"}]}`, input)
	if err != nil || !strings.Contains(text, "Unconfirmed Indicator") || !strings.Contains(text, input[0].Description) || strings.Contains(text, "<script>") || strings.Contains(text, "\n# invented") || strings.Index(text, "Finding f2") > strings.Index(text, "Finding f1") {
		t.Fatal("report changed or activated supplied evidence", err)
	}
	for _, unsupported := range []string{"Security Advisory Team", "query logs", "stack traces", "single instance"} {
		if strings.Contains(text, unsupported) {
			t.Fatal("report introduced an unsupported observation")
		}
	}
}
