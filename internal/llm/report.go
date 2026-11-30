package llm

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
)

const reportPlanSchema = `{"type":"object","additionalProperties":false,"required":["finding_order","next_steps"],"properties":{"finding_order":{"type":"array","maxItems":1000,"items":{"type":"string","minLength":1,"maxLength":256}},"next_steps":{"type":"array","maxItems":1000,"items":{"type":"object","additionalProperties":false,"required":["finding_id","action"],"properties":{"finding_id":{"type":"string","minLength":1,"maxLength":256},"action":{"type":"string","enum":["verify_reproduction","inspect_diagnostics","review_error_handling","manual_review"]}}}}}}`

// Only application-owned suggestions can appear beside the supplied observations.
var reportActions = map[string]string{
	"verify_reproduction":   "Check reproducibility against comparable controls.",
	"inspect_diagnostics":   "Inspect the available response evidence for diagnostic information.",
	"review_error_handling": "Review error handling; whether a change is required remains unverified.",
	"manual_review":         "Review the supplied evidence manually before assigning security impact.",
}

func validateReportInputs(findings []triage.LLMReportInput) error {
	seen := make(map[string]bool, len(findings))
	for _, f := range findings {
		if strings.TrimSpace(f.ID) == "" || len(f.ID) > 256 || strings.ContainsFunc(f.ID, unicode.IsControl) || seen[f.ID] {
			return errors.New("report requires distinct nonempty finding identifiers")
		}
		seen[f.ID] = true
	}
	return nil
}

// Preflight the longest permitted rendering before accepting work or calling a model.
func (p *provider) ValidateReportInput(findings []triage.LLMReportInput) error {
	if err := checkPromptInput(findings); err != nil {
		return &model.LLMError{Code: "LLM_INPUT_TOO_LARGE"}
	}
	if err := validateReportInputs(findings); err != nil {
		return err
	}
	if len(triage.BuildReportPrompt(findings)) > maxPromptBytes {
		return &model.LLMError{Code: "LLM_INPUT_TOO_LARGE"}
	}
	longest := ""
	for _, action := range reportActions {
		if len(action) > len(longest) {
			longest = action
		}
	}
	order := make([]string, 0, len(findings))
	byID := make(map[string]triage.LLMReportInput, len(findings))
	actions := make(map[string]string, len(findings))
	for _, finding := range findings {
		order = append(order, finding.ID)
		byID[finding.ID], actions[finding.ID] = finding, longest
	}
	if _, err := renderReportMetadata(order, byID, actions); err != nil {
		return &model.LLMError{Code: "LLM_REPORT_TOO_LARGE"}
	}
	return nil
}

// Strict references prevent fabricated findings, omitted evidence and free-form claims.
func renderGroundedReport(content string, findings []triage.LLMReportInput) (string, error) {
	if len(content) > maxAnalysisBytes {
		return "", errors.New("report plan exceeds size limit")
	}
	fields, err := exactJSONObject(content, "finding_order", "next_steps")
	if err != nil {
		return "", err
	}
	var order []string
	var steps []json.RawMessage
	if json.Unmarshal(fields["finding_order"], &order) != nil || len(order) != len(findings) || json.Unmarshal(fields["next_steps"], &steps) != nil || len(steps) > len(findings) {
		return "", errors.New("invalid report selection")
	}
	byID := make(map[string]triage.LLMReportInput, len(findings))
	for _, f := range findings {
		byID[f.ID] = f
	}
	seen := make(map[string]bool, len(order))
	for _, id := range order {
		if _, ok := byID[id]; !ok || seen[id] {
			return "", errors.New("report references unknown or duplicate findings")
		}
		seen[id] = true
	}
	// At most one bounded suggestion belongs to each real finding.
	actions := make(map[string]string, len(steps))
	for _, raw := range steps {
		step, err := exactJSONObject(string(raw), "finding_id", "action")
		if err != nil {
			return "", err
		}
		var id, action string
		if json.Unmarshal(step["finding_id"], &id) != nil || json.Unmarshal(step["action"], &action) != nil || !seen[id] || actions[id] != "" || reportActions[action] == "" {
			return "", errors.New("invalid report recommendation")
		}
		actions[id] = reportActions[action]
	}
	return renderReportMetadata(order, byID, actions)
}

// Both admission and final rendering use the same metadata and escaping rules.
func renderReportMetadata(order []string, byID map[string]triage.LLMReportInput, actions map[string]string) (string, error) {
	var out strings.Builder
	fmt.Fprintf(&out, "## Executive summary\n\n%d supplied findings are listed for human review. Severity and classification below are supplied metadata, not independent verification.\n\n## Technical details\n", len(order))
	for _, id := range order {
		f := byID[id]
		fmt.Fprintf(&out, "\n### Finding %s\n", reportLiteral(id))
		for _, field := range []struct{ label, value string }{
			{"Endpoint category", f.Endpoint}, {"Finding type", f.Type}, {"Supplied severity", f.Severity}, {"Supplied classification", f.Classification}, {"Supplied description (unverified)", f.Description},
		} {
			if field.value != "" {
				fmt.Fprintf(&out, "\n- **%s:** %s\n", field.label, reportLiteral(field.value))
			}
		}
	}
	out.WriteString("\n## Recommended next steps\n\nSuggested checks below are advisory; they do not establish a cause or security impact.\n")
	for _, id := range order {
		action := actions[id]
		if action == "" {
			action = reportActions["manual_review"]
		}
		fmt.Fprintf(&out, "\n- **%s:** %s\n", reportLiteral(id), action)
	}
	out.WriteString("\n## Scope and missing evidence\n\nThis report covers only the supplied findings. Reproduction counts, authorship, diagnostic details and conclusions absent from the supplied metadata have not been established.\n")
	return checkedText(out.String())
}

// Keep untrusted metadata literal in Markdown, including headings and raw HTML.
func reportLiteral(value string) string {
	return strings.NewReplacer("\\", "\\\\", "`", "\\`", "*", "\\*", "_", "\\_", "[", "\\[", "]", "\\]", "<", "&lt;", ">", "&gt;", "\r", " ", "\n", " ", "#", "\\#").Replace(value)
}
