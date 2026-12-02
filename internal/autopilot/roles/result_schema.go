package roles

import (
	"encoding/json"
	"strings"

	"ffuuzz/internal/autopilot/contract"
)

// The wire schema describes complete child results. ParseResult retains the
// authoritative byte bounds and conditional outcome/postcondition checks.
func fullSchemaFor(role string) (json.RawMessage, error) {
	object := func(properties map[string]any, required ...string) map[string]any {
		return map[string]any{"type": "object", "properties": properties, "required": required, "additionalProperties": false}
	}
	text := func(maximum int) map[string]any {
		return map[string]any{"type": "string", "minLength": 1, "maxLength": maximum, "pattern": `\S`}
	}
	id := func() map[string]any {
		return map[string]any{"type": "string", "format": "uuid", "pattern": `^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`}
	}
	array := func(item any, maximum int) map[string]any {
		return map[string]any{"type": "array", "items": item, "maxItems": maximum}
	}
	refs := func() map[string]any {
		value := array(id(), 64)
		value["uniqueItems"] = true
		return value
	}
	var data map[string]any
	switch role {
	case "recon":
		dependency := object(map[string]any{"operation_ref": id(), "depends_on": refs()}, "operation_ref", "depends_on")
		coverage := object(map[string]any{"usable_operation_refs": refs(), "missing_inputs": array(text(2048), 64)}, "usable_operation_refs", "missing_inputs")
		data = object(map[string]any{"operation_refs": refs(), "exchange_refs": refs(), "setup_dependencies": array(dependency, 64), "coverage": coverage}, "operation_refs", "exchange_refs", "setup_dependencies", "coverage")
	case "fuzzer":
		data = object(map[string]any{"operation_refs": refs(), "campaign_refs": refs(), "run_refs": refs(), "statistics_refs": refs(), "finding_refs": refs(), "completion_condition": map[string]any{"type": "string", "enum": []string{"run_terminal", "run_started"}}, "pending_observation": map[string]any{"type": "boolean"}}, "operation_refs", "campaign_refs", "run_refs", "statistics_refs", "finding_refs", "completion_condition", "pending_observation")
	case "triage":
		assessment := object(map[string]any{"finding_ref": id(), "evidence_refs": refs(), "interpretation": text(2048)}, "finding_ref", "evidence_refs", "interpretation")
		data = object(map[string]any{"finding_refs": refs(), "evidence_refs": refs(), "attempt_refs": refs(), "assessments": array(assessment, 64)}, "finding_refs", "evidence_refs", "attempt_refs", "assessments")
	case "reporter":
		recommendation := object(map[string]any{"finding_id": id(), "category": map[string]any{"type": "string", "enum": []string{"verify_reproduction", "inspect_diagnostics", "review_error_handling", "collect_inputs", "manual_review"}}, "comment": text(2048)}, "finding_id", "category", "comment")
		data = object(map[string]any{"priority_finding_ids": refs(), "recommendations": array(recommendation, 16)}, "priority_finding_ids", "recommendations")
	default:
		return nil, contract.ErrInvalid
	}
	return json.Marshal(object(map[string]any{
		"schema_version": map[string]any{"type": "integer", "const": 1},
		"outcome":        map[string]any{"type": "string", "enum": []string{"ready", "partial", "needs_input"}},
		"summary":        text(4096), "data": data,
		"limitations": array(text(2048), 16), "questions": array(text(2048), 8),
	}, "schema_version", "outcome", "summary", "data", "limitations", "questions"))
}

func structuredProfileBody(body string) string {
	// Embedded profiles retain the string-wire examples for legacy callers.
	// Structured callers receive that same role policy without a duplicate data
	// schema; the complete schema is advertised on their native finish tool.
	const intro = "\nThe required `data` shape is:\n"
	if index := strings.Index(body, intro); index >= 0 {
		start := index + len(intro)
		if strings.HasPrefix(body[start:], "```json\n") {
			content := start + len("```json\n")
			if end := strings.Index(body[content:], "\n```"); end >= 0 {
				body = body[:index] + body[content+end+len("\n```"):]
			}
		}
	}
	const conditional = "Finish explicitly with one native `finish` tool invocation using its current schema. If it exposes `schema_version`, `outcome`, `summary`, `data`, `limitations` and `questions`, pass that result object directly. If it exposes `answer`, place exactly one serialized result JSON object in that string."
	return strings.Replace(body, conditional, "Finish explicitly with one native `finish` tool invocation. Pass the complete result object directly as its tool arguments, without an answer wrapper.", 1)
}
