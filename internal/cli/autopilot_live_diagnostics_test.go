package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/roles"
	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
)

type autopilotLiveSchemaIssue struct {
	Path, Category string
}

type autopilotLiveToolDiagnostic struct {
	Tool              string
	KnownFields       []string
	MissingRequired   []string
	ExtraCount        int
	ExtraKnownNames   []string
	ArgumentsValid    bool
	CallIDValid       bool
	SchemaCompiled    bool
	SchemaValid       bool
	SchemaIssues      []autopilotLiveSchemaIssue
	IssuesTruncated   bool
	RoleResultChecked bool
	RoleResultValid   bool
	RoleResultIssue   string
	RoleResultOutcome string
	ProposalVersion   string
	PlanStepCount     int
	PlanRoles         []string
	PlanInputKinds    [][]string
	PlanGraphIssues   []string
	DelegateVersion   string
	ReportingTarget   string
}

type autopilotLiveDiagnostic struct {
	Role                  string
	Categories            []string
	Calls                 []autopilotLiveToolDiagnostic
	PrivateHistoryEntries int
	PrivateHistoryBytes   int
	ToolChoice            string
	FinishReason          string
	ProposalFailures      []string
	CandidateRejections   int
}

// This diagnostic never returns values, model text, reasoning, arbitrary field
// names or validation error strings. It inspects the actual outbound schema and
// inbound bytes without modifying either or deciding whether the test passes.
func autopilotLiveDiagnose(request, response []byte) autopilotLiveDiagnostic {
	out := autopilotLiveDiagnostic{Role: "unknown", Categories: []string{}, Calls: []autopilotLiveToolDiagnostic{}, ToolChoice: "default", FinishReason: "absent", ProposalFailures: []string{}}
	var sent struct {
		ToolChoice json.RawMessage `json:"tool_choice"`
		Messages   []struct {
			Role             string            `json:"role"`
			Content          string            `json:"content"`
			ToolCallID       string            `json:"tool_call_id"`
			Reasoning        string            `json:"reasoning"`
			ReasoningContent string            `json:"reasoning_content"`
			ToolCalls        []json.RawMessage `json:"tool_calls"`
		} `json:"messages"`
		Tools []struct {
			Function struct {
				Name       string          `json:"name"`
				Parameters json.RawMessage `json:"parameters"`
			} `json:"function"`
		} `json:"tools"`
	}
	if json.Unmarshal(request, &sent) != nil {
		out.Categories = append(out.Categories, "request_json_invalid")
		return out
	}
	for _, message := range sent.Messages {
		if message.Role == "user" && strings.Contains(message.Content, "ROLE_RESULT_REJECTED:") {
			out.CandidateRejections++
		}
	}
	if len(sent.ToolChoice) > 0 {
		var choice string
		_ = json.Unmarshal(sent.ToolChoice, &choice)
		switch choice {
		case "required", "auto", "none":
			out.ToolChoice = choice
		default:
			out.ToolChoice = "unknown"
		}
	}
	proposalCalls := map[string]bool{}
	var currentPlan *int64
	reportingTarget := ""
	for _, message := range sent.Messages {
		if message.Role == "assistant" && len(message.ToolCalls) == 1 && (message.Reasoning != "" || message.ReasoningContent != "") {
			out.PrivateHistoryEntries++
			out.PrivateHistoryBytes += len(message.Reasoning) + len(message.ReasoningContent)
		}
		if message.Role == "user" {
			var boundary struct {
				PlanVersion     *int64            `json:"plan_version"`
				Messages        []json.RawMessage `json:"user_messages"`
				ReportingStepID string            `json:"reporting_step_id"`
			}
			if json.Unmarshal([]byte(message.Content), &boundary) == nil && boundary.Messages != nil && boundary.PlanVersion != nil && *boundary.PlanVersion >= 0 && *boundary.PlanVersion <= contract.MaxPlans {
				currentPlan = boundary.PlanVersion
				reportingTarget = boundary.ReportingStepID
			}
		}
		if message.Role == "assistant" && len(proposalCalls) < 128 {
			for _, raw := range message.ToolCalls {
				var call struct {
					ID       string
					Function struct{ Name string }
				}
				if json.Unmarshal(raw, &call) == nil && call.Function.Name == "propose_plan" {
					proposalCalls[call.ID] = true
				}
			}
		}
		if message.Role == "tool" && proposalCalls[message.ToolCallID] && len(out.ProposalFailures) < 6 {
			start, end := strings.IndexByte(message.Content, '{'), strings.LastIndexByte(message.Content, '}')
			if start >= 0 && end >= start {
				var failure struct{ Code string }
				if json.Unmarshal([]byte(message.Content[start:end+1]), &failure) == nil && failure.Code != "" {
					out.ProposalFailures = append(out.ProposalFailures, autopilotLiveFailureCode(failure.Code))
				}
			}
		}
	}
	schemas := map[string]json.RawMessage{}
	for _, tool := range sent.Tools {
		schemas[tool.Function.Name] = tool.Function.Parameters
	}
	switch {
	case schemas["get_task_context"] != nil:
		out.Role = "planner"
	case schemas["get_endpoint_tree"] != nil:
		out.Role = "recon"
	case schemas["get_mutation_catalog"] != nil:
		out.Role = "fuzzer"
	case schemas["get_task_report_input"] != nil:
		out.Role = "reporter"
	case schemas["list_findings"] != nil:
		out.Role = "triage"
	}
	var received struct {
		Error   json.RawMessage `json:"error"`
		Choices []struct {
			FinishReason string `json:"finish_reason"`
			Message      struct {
				Role         string                       `json:"role"`
				Content      any                          `json:"content"`
				Refusal      any                          `json:"refusal"`
				FunctionCall json.RawMessage              `json:"function_call"`
				ToolCalls    []map[string]json.RawMessage `json:"tool_calls"`
			} `json:"message"`
		} `json:"choices"`
	}
	if json.Unmarshal(response, &received) != nil {
		out.Categories = append(out.Categories, "response_json_invalid")
		return out
	}
	if len(received.Error) != 0 && string(received.Error) != "null" {
		out.Categories = append(out.Categories, "provider_error_present")
	}
	if len(received.Choices) != 1 {
		out.Categories = append(out.Categories, "choice_count_invalid")
		return out
	}
	choice := received.Choices[0]
	switch choice.FinishReason {
	case "stop", "tool_calls", "length", "content_filter":
		out.FinishReason = choice.FinishReason
	case "":
		out.FinishReason = "absent"
	default:
		out.FinishReason = "unknown"
	}
	// The caller rejects a truncated envelope before interpreting its message or
	// calls. Incomplete calls cannot establish a missing-call or schema failure.
	if choice.FinishReason == "length" {
		out.Categories = append(out.Categories, "output_incomplete")
		return out
	}
	if choice.Message.Role != "assistant" {
		out.Categories = append(out.Categories, "assistant_role_invalid")
	}
	if choice.Message.Refusal != nil {
		if text, ok := choice.Message.Refusal.(string); !ok || text != "" {
			out.Categories = append(out.Categories, "refusal_present")
		}
	}
	if len(choice.Message.FunctionCall) != 0 && string(choice.Message.FunctionCall) != "null" {
		out.Categories = append(out.Categories, "legacy_function_call_present")
	}
	if content, ok := choice.Message.Content.(string); choice.Message.Content != nil && (!ok || len(content) > 32<<10 || !utf8.ValidString(content) || strings.ContainsRune(content, 0)) {
		out.Categories = append(out.Categories, "assistant_content_invalid")
	}
	if len(choice.Message.ToolCalls) == 0 {
		out.Categories = append(out.Categories, "explicit_tool_call_missing")
		return out
	}
	if len(choice.Message.ToolCalls) != 1 || choice.FinishReason != "tool_calls" {
		out.Categories = append(out.Categories, "tool_call_completion_invalid")
	}
	for _, call := range choice.Message.ToolCalls {
		var id, kind string
		var function map[string]json.RawMessage
		_ = json.Unmarshal(call["id"], &id)
		_ = json.Unmarshal(call["type"], &kind)
		_ = json.Unmarshal(call["function"], &function)
		if len(call) != 3 || kind != "function" || len(function) != 2 {
			out.Categories = append(out.Categories, "tool_call_shape_invalid")
		}
		var name, arguments string
		_ = json.Unmarshal(function["name"], &name)
		_ = json.Unmarshal(function["arguments"], &arguments)
		diagnostic := autopilotLiveDiagnoseTool(name, id, arguments, schemas[name])
		if name == "propose_plan" {
			var proposal struct{ Version *int64 }
			_ = json.Unmarshal([]byte(arguments), &proposal)
			diagnostic.ProposalVersion = autopilotLiveVersionRelation(proposal.Version, currentPlan)
			diagnostic.PlanStepCount, diagnostic.PlanRoles, diagnostic.PlanGraphIssues = autopilotLivePlanGraph(arguments)
			diagnostic.PlanInputKinds = autopilotLivePlanInputKinds(arguments)
		}
		if name == "delegate_role" {
			var delegation struct {
				Version *int64 `json:"plan_version"`
				StepID  string `json:"step_id"`
			}
			parseErr := json.Unmarshal([]byte(arguments), &delegation)
			diagnostic.DelegateVersion = autopilotLiveVersionRelation(delegation.Version, currentPlan)
			switch {
			case reportingTarget == "":
				diagnostic.ReportingTarget = "not_reporting"
			case parseErr != nil || delegation.StepID == "":
				diagnostic.ReportingTarget = "unknown"
			case delegation.StepID == reportingTarget:
				diagnostic.ReportingTarget = "match"
			default:
				diagnostic.ReportingTarget = "different"
			}
		}
		if name == "finish" && out.Role != "planner" && out.Role != "unknown" {
			resultJSON := arguments
			var advertised struct {
				Properties map[string]json.RawMessage `json:"properties"`
			}
			_ = json.Unmarshal(schemas[name], &advertised)
			var finish struct {
				Answer string `json:"answer"`
			}
			legacy := advertised.Properties["answer"] != nil
			if !legacy || json.Unmarshal([]byte(arguments), &finish) == nil {
				if legacy {
					resultJSON = finish.Answer
				}
				parsed, parseErr := roles.ParseResult(out.Role, resultJSON)
				if !legacy {
					parsed, parseErr = roles.ParseNativeResult(out.Role, resultJSON)
				}
				diagnostic.RoleResultChecked = true
				diagnostic.RoleResultValid = parseErr == nil
				if parseErr == nil {
					diagnostic.RoleResultOutcome = parsed.Outcome
				}
				if parseErr != nil {
					diagnostic.RoleResultIssue = "role_result_invalid"
					var envelope struct {
						Outcome     string            `json:"outcome"`
						Limitations []json.RawMessage `json:"limitations"`
						Questions   []json.RawMessage `json:"questions"`
					}
					if json.Unmarshal([]byte(resultJSON), &envelope) == nil {
						if envelope.Outcome == "partial" && len(envelope.Limitations) == 0 {
							diagnostic.RoleResultIssue = "partial_without_limitations"
						}
						if envelope.Outcome == "needs_input" && len(envelope.Questions) == 0 {
							diagnostic.RoleResultIssue = "needs_input_without_questions"
						}
					}
				}
			}
		}
		out.Calls = append(out.Calls, diagnostic)
	}
	return out
}

func autopilotLiveVersionRelation(proposed, current *int64) string {
	if proposed == nil || current == nil {
		return "unknown"
	}
	switch {
	case *proposed == *current+1:
		return "next"
	case *proposed == *current:
		return "current"
	case *proposed < *current:
		return "older"
	default:
		return "ahead"
	}
}

func autopilotLiveDiagnoseTool(name, id, arguments string, rawSchema json.RawMessage) autopilotLiveToolDiagnostic {
	out := autopilotLiveToolDiagnostic{Tool: "unknown", KnownFields: []string{}, MissingRequired: []string{}, ExtraKnownNames: []string{},
		CallIDValid: id != "" && len(id) <= 128 && utf8.ValidString(id) && !strings.ContainsRune(id, 0)}
	knownTool := name == "finish"
	for _, role := range []string{"planner", "recon", "fuzzer", "triage", "reporter"} {
		for _, candidate := range policy.ToolNames(role) {
			knownTool = knownTool || name == candidate
		}
	}
	if !knownTool || len(rawSchema) == 0 {
		return out
	}
	out.Tool = name
	schema, canonical, err := roles.CompileToolSchema(rawSchema)
	if err != nil {
		return out
	}
	out.SchemaCompiled = true
	value, err := roles.ParseToolJSON([]byte(arguments))
	object, isObject := value.(map[string]any)
	if err != nil || !isObject {
		return out
	}
	validationErr := schema.Validate(value)
	out.ArgumentsValid, out.SchemaValid = true, validationErr == nil
	out.SchemaIssues, out.IssuesTruncated = autopilotLiveSchemaIssues(validationErr)
	var fields struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
	}
	if json.Unmarshal(canonical, &fields) != nil {
		return out
	}
	for field := range object {
		known := autopilotLiveKnownField(field)
		if known {
			out.KnownFields = append(out.KnownFields, field)
		}
		if _, allowed := fields.Properties[field]; !allowed {
			out.ExtraCount++
			if known {
				out.ExtraKnownNames = append(out.ExtraKnownNames, field)
			}
		}
	}
	for _, required := range fields.Required {
		if _, present := object[required]; !present && autopilotLiveKnownField(required) {
			out.MissingRequired = append(out.MissingRequired, required)
		}
	}
	sort.Strings(out.KnownFields)
	sort.Strings(out.MissingRequired)
	sort.Strings(out.ExtraKnownNames)
	return out
}

// Inspect typed validation metadata only. Error text, schema URLs, expected
// enums/patterns and actual values can contain private data and are never read.
func autopilotLiveSchemaIssues(err error) ([]autopilotLiveSchemaIssue, bool) {
	issues := []autopilotLiveSchemaIssue{}
	var validation *jsonschema.ValidationError
	if err == nil || !errors.As(err, &validation) {
		return issues, false
	}
	seen := map[autopilotLiveSchemaIssue]bool{}
	visited, truncated := 0, false
	add := func(location []string, category string) {
		issue := autopilotLiveSchemaIssue{autopilotLiveSchemaPath(location), category}
		if seen[issue] {
			return
		}
		seen[issue] = true
		if len(issues) == 16 {
			truncated = true
			return
		}
		issues = append(issues, issue)
	}
	var walk func(*jsonschema.ValidationError)
	walk = func(failure *jsonschema.ValidationError) {
		if failure == nil {
			return
		}
		if visited == 128 {
			truncated = true
			return
		}
		visited++
		category := "other"
		switch detail := failure.ErrorKind.(type) {
		case *kind.Schema, *kind.Group, *kind.Reference, *kind.AllOf, *kind.AnyOf, *kind.OneOf:
			if len(failure.Causes) > 0 {
				category = ""
			} else {
				category = "combination"
			}
		case *kind.Required:
			category = ""
			for _, missing := range detail.Missing {
				location := append(append([]string{}, failure.InstanceLocation...), missing)
				add(location, "required")
			}
		case *kind.Type:
			category = "type"
		case *kind.Enum:
			category = "enum"
		case *kind.Const:
			category = "const"
		case *kind.Format:
			category = "format"
		case *kind.Pattern:
			category = "pattern"
		case *kind.AdditionalProperties:
			category = "additional_properties"
		case *kind.MinLength:
			category = "min_length"
		case *kind.MaxLength:
			category = "max_length"
		case *kind.MinItems:
			category = "min_items"
		case *kind.MaxItems:
			category = "max_items"
		case *kind.UniqueItems:
			category = "unique_items"
		case *kind.Minimum:
			category = "minimum"
		case *kind.Maximum:
			category = "maximum"
		case *kind.FalseSchema:
			category = "false_schema"
		}
		if category != "" {
			add(failure.InstanceLocation, category)
		}
		for _, cause := range failure.Causes {
			walk(cause)
		}
	}
	walk(validation)
	sort.Slice(issues, func(i, j int) bool {
		if issues[i].Path == issues[j].Path {
			return issues[i].Category < issues[j].Category
		}
		return issues[i].Path < issues[j].Path
	})
	return issues, truncated
}

// Normalize only the fixed Planner grammar and known root tool fields. An
// arbitrary argument/schema field can never become a diagnostic path segment.
func autopilotLiveSchemaPath(location []string) string {
	if len(location) == 0 {
		return "$"
	}
	if len(location) > 7 || len(location[0]) > 64 {
		return "unknown_path"
	}
	if len(location) == 1 && autopilotLiveKnownField(location[0]) {
		return location[0]
	}
	parts := append([]string{}, location...)
	for index, part := range parts {
		if len(part) > 64 {
			return "unknown_path"
		}
		if value, err := strconv.Atoi(part); err == nil && value >= 0 && strconv.Itoa(value) == part {
			parts[index] = "[]"
		}
	}
	path := strings.ReplaceAll(strings.Join(parts, "."), ".[]", "[]")
	switch path {
	case "steps[]", "steps[].id", "steps[].role", "steps[].objective", "steps[].input", "steps[].depends_on", "steps[].depends_on[]", "steps[].required", "steps[].input.completion_condition", "steps[].input.input_sources", "steps[].input.input_sources[]", "steps[].input.input_sources[].kind", "steps[].input.input_sources[].id", "steps[].input.input_sources[].step_id":
		return path
	default:
		return "unknown_path"
	}
}

func autopilotLiveKnownField(name string) bool {
	switch name {
	case "snapshot_id", "view", "offset", "limit", "answer", "schema_version", "outcome", "summary", "data", "limitations", "questions", "version", "constraints_ref", "steps", "plan_version", "step_id", "finding_ref", "run_ref", "attempt_ref", "runs", "wait_ms", "question", "details", "reason", "draft_ref", "campaign_ref":
		return true
	default:
		return false
	}
}

func TestAutopilotLiveDiagnosticsCountPrivateHistoryWithoutText(t *testing.T) {
	const secret = "SYNTHETIC_PRIVATE_HISTORY_CANARY"
	request, _ := json.Marshal(map[string]any{
		"tools": []any{map[string]any{"function": map[string]any{"name": "get_endpoint_tree", "parameters": map[string]any{"type": "object", "properties": map[string]any{}}}}},
		"messages": []any{
			map[string]any{"role": "assistant", "reasoning": secret, "tool_calls": []any{map[string]any{"id": "synthetic"}}},
			map[string]any{"role": "user", "reasoning": secret},
		},
	})
	diagnostic := autopilotLiveDiagnose(request, autopilotLiveDiagnosticResponse(t, "get_endpoint_tree", `{}`))
	if diagnostic.PrivateHistoryEntries != 1 || diagnostic.PrivateHistoryBytes != len(secret) || strings.Contains(fmt.Sprintf("%+v", diagnostic), secret) {
		t.Fatal("private history diagnostic must expose only bounded counts")
	}
}

func TestAutopilotLiveDiagnosticsCheckAdvertisedFinishFormat(t *testing.T) {
	const result = `{"schema_version":1,"outcome":"ready","summary":"PRIVATE_PROSE_CANARY","data":{"operation_refs":[],"exchange_refs":[],"setup_dependencies":[],"coverage":{"usable_operation_refs":[],"missing_inputs":[]}},"limitations":[],"questions":[]}`
	for _, legacy := range []bool{false, true} {
		for _, partial := range []bool{false, true} {
			rawResult := result
			if partial {
				rawResult = strings.Replace(result, `"outcome":"ready"`, `"outcome":"partial"`, 1)
			}
			schema := `{"type":"object","properties":{"schema_version":{},"outcome":{},"summary":{},"data":{},"limitations":{},"questions":{}},"required":["schema_version","outcome","summary","data","limitations","questions"]}`
			arguments := rawResult
			if legacy {
				schema = `{"type":"object","properties":{"answer":{"type":"string"}},"required":["answer"]}`
				encoded, _ := json.Marshal(map[string]string{"answer": rawResult})
				arguments = string(encoded)
			}
			request := []byte(`{"tools":[{"function":{"name":"get_endpoint_tree","parameters":{"type":"object","properties":{}}}},{"function":{"name":"finish","parameters":` + schema + `}}]}`)
			diagnostic := autopilotLiveDiagnose(request, autopilotLiveDiagnosticResponse(t, "finish", arguments))
			if diagnostic.Role != "recon" || len(diagnostic.Calls) != 1 {
				t.Fatal("finish diagnostic lost role association")
			}
			call := diagnostic.Calls[0]
			if !call.SchemaValid || !call.RoleResultChecked || call.RoleResultValid == partial || partial && call.RoleResultIssue != "partial_without_limitations" {
				t.Fatal("finish diagnostic did not follow advertised format", legacy, partial)
			}
			if strings.Contains(fmt.Sprintf("%+v", diagnostic), "PRIVATE_PROSE_CANARY") {
				t.Fatal("finish diagnostic retained private prose")
			}
		}
	}
}

func autopilotLiveLogSnapshot(t *testing.T, snapshot contract.AutopilotSnapshot) {
	t.Helper()
	for index, step := range snapshot.Steps {
		role := "unknown"
		switch step.Role {
		case "recon", "fuzzer", "triage", "reporter":
			role = step.Role
		}
		t.Logf("host accepted step index=%d role=%s required=%t status=%s", index, role, step.Required, autopilotLiveStatus(step.Status))
	}
	for index, turn := range snapshot.Turns {
		code := "none"
		if turn.Failure != nil {
			code = autopilotLiveFailureCode(turn.Failure.Code)
		}
		t.Logf("host Planner turn index=%d status=%s failure_code=%s", index, autopilotLiveStatus(turn.Status), code)
	}
	for index, delegation := range snapshot.Delegations {
		code := "none"
		if delegation.Failure != nil {
			code = autopilotLiveFailureCode(delegation.Failure.Code)
		}
		outcome := "none"
		if delegation.Result != nil {
			switch delegation.Result.Outcome {
			case "ready", "partial", "needs_input":
				outcome = delegation.Result.Outcome
			default:
				outcome = "unknown"
			}
		}
		t.Logf("host delegation index=%d status=%s failure_code=%s cleanup_pending=%t result_present=%t outcome=%s", index, autopilotLiveStatus(delegation.Status), code, delegation.CleanupPending, delegation.Result != nil, outcome)
	}
}

func autopilotLiveStatus(status string) string {
	switch status {
	case "pending", "running", "completed", "failed", "cancelled", "interrupted", "waiting_user", "partial", "needs_input":
		return status
	default:
		return "unknown"
	}
}

func autopilotLiveFailureCode(code string) string {
	switch code {
	case "OPERATION_FAILED", "INTERRUPTED", "BUDGET_EXHAUSTED", "INPUTS_UNAVAILABLE", "INVALID_ROLE_RESULT", "PERMISSION_DENIED", "BACKEND_UNAVAILABLE", "NO_PLAN_PROGRESS", "IDENTITY_CONFLICT", "PLAN_SOURCE_ROLE_INVALID":
		return code
	default:
		if contract.ModelFailure(code) != nil {
			return code
		}
		return "UNKNOWN"
	}
}

func TestAutopilotLiveDiagnosticsUseAdvertisedSchemaWithoutPrivateValues(t *testing.T) {
	const schema = `{"type":"object","properties":{"snapshot_id":{"type":"string"},"offset":{"type":"integer","minimum":0},"limit":{"type":"integer","minimum":1,"maximum":16}},"required":["snapshot_id","offset","limit"],"additionalProperties":false}`
	request := []byte(`{"tools":[{"function":{"name":"inspect_inputs","parameters":` + schema + `}},{"function":{"name":"get_endpoint_tree","parameters":` + schema + `}}]}`)
	for _, test := range []struct {
		name, args, missing string
		extra               int
		valid               bool
	}{
		{"valid", `{"snapshot_id":"PRIVATE_VALUE_CANARY","offset":0,"limit":16}`, "", 0, true},
		{"extra_view", `{"snapshot_id":"PRIVATE_VALUE_CANARY","offset":0,"limit":16,"view":"PRIVATE_VALUE_CANARY"}`, "", 1, false},
		{"wrong_type", `{"snapshot_id":"PRIVATE_VALUE_CANARY","offset":"PRIVATE_VALUE_CANARY","limit":16}`, "", 0, false},
		{"missing_required", `{"snapshot_id":"PRIVATE_VALUE_CANARY","limit":16}`, "offset", 0, false},
		{"private_extra_name", `{"snapshot_id":"PRIVATE_VALUE_CANARY","offset":0,"limit":16,"PRIVATE_FIELD_CANARY":"PRIVATE_VALUE_CANARY"}`, "", 1, false},
		{"duplicate", `{"snapshot_id":"PRIVATE_VALUE_CANARY","offset":0,"offset":1,"limit":16}`, "", 0, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := autopilotLiveDiagnosticResponse(t, "inspect_inputs", test.args)
			diagnostic := autopilotLiveDiagnose(request, response)
			if diagnostic.Role != "recon" || len(diagnostic.Calls) != 1 {
				t.Fatal("missing actual request/tool association", diagnostic)
			}
			call := diagnostic.Calls[0]
			if call.Tool != "inspect_inputs" || call.SchemaValid != test.valid || call.ExtraCount != test.extra || strings.Join(call.MissingRequired, ",") != test.missing || !call.CallIDValid {
				t.Fatal("wrong schema-only diagnostic", diagnostic)
			}
			if test.name == "extra_view" && strings.Join(call.ExtraKnownNames, ",") != "view" {
				t.Fatal("known extra view was not identified", diagnostic)
			}
			text := fmt.Sprintf("%+v", diagnostic)
			for _, secret := range []string{"PRIVATE_VALUE_CANARY", "PRIVATE_FIELD_CANARY", "PRIVATE_REASONING_CANARY", "PRIVATE_PROSE_CANARY", "PRIVATE_AUTH_CANARY"} {
				if strings.Contains(text, secret) {
					t.Fatal("diagnostics retained private content")
				}
			}
		})
	}
}

func TestAutopilotLiveDiagnosticsKeepEnvelopeAndHostCodesBounded(t *testing.T) {
	request := []byte(`{"tools":[]}`)
	for _, test := range []struct{ response, category string }{
		{`not-json PRIVATE_PROSE_CANARY`, "response_json_invalid"},
		{`{"choices":[]}`, "choice_count_invalid"},
		{`{"choices":[{"finish_reason":"stop","message":{"role":"assistant","content":"PRIVATE_PROSE_CANARY","reasoning":"PRIVATE_REASONING_CANARY"}}]}`, "explicit_tool_call_missing"},
		{`{"error":"PRIVATE_AUTH_CANARY","choices":[]}`, "provider_error_present"},
	} {
		diagnostic := autopilotLiveDiagnose(request, []byte(test.response))
		text := fmt.Sprintf("%+v", diagnostic)
		if !strings.Contains(strings.Join(diagnostic.Categories, ","), test.category) || strings.Contains(text, "PRIVATE_") {
			t.Fatal("unsafe or missing envelope category", diagnostic)
		}
	}
	diagnostic := autopilotLiveDiagnose(request, autopilotLiveDiagnosticResponse(t, "PRIVATE_TOOL_CANARY", `{"PRIVATE_FIELD_CANARY":"PRIVATE_VALUE_CANARY"}`))
	if len(diagnostic.Calls) != 1 || diagnostic.Calls[0].Tool != "unknown" || strings.Contains(fmt.Sprintf("%+v", diagnostic), "PRIVATE_") || autopilotLiveFailureCode("PRIVATE_FAILURE_CANARY") != "UNKNOWN" || autopilotLiveStatus("PRIVATE_STATUS_CANARY") != "unknown" {
		t.Fatal("untrusted names entered diagnostics", diagnostic)
	}
}

func TestAutopilotLiveDiagnosticsClassifyTruncatedOutputBeforeCalls(t *testing.T) {
	request := []byte(`{"tools":[{"function":{"name":"get_task_context","parameters":{"type":"object","properties":{}}}}]}`)
	for _, calls := range []string{
		``,
		`,"tool_calls":[]`,
		`,"tool_calls":[{"id":"PRIVATE_CALL_CANARY","type":"function","function":{"name":"finish","arguments":"{\"answer\":"}}]`,
	} {
		response := []byte(`{"choices":[{"finish_reason":"length","message":{"role":"assistant","content":"PRIVATE_PROSE_CANARY","reasoning":"PRIVATE_REASONING_CANARY"` + calls + `}}]}`)
		diagnostic := autopilotLiveDiagnose(request, response)
		if diagnostic.FinishReason != "length" || len(diagnostic.Categories) != 1 || diagnostic.Categories[0] != "output_incomplete" || len(diagnostic.Calls) != 0 {
			t.Fatal("truncated output misclassified as missing or invalid calls", diagnostic)
		}
		if strings.Contains(fmt.Sprintf("%+v", diagnostic), "PRIVATE_") {
			t.Fatal("truncated output diagnostic retained private content")
		}
	}
}

func TestAutopilotLiveDiagnosticsBoundFinishReason(t *testing.T) {
	request := []byte(`{"tools":[]}`)
	for _, tc := range []struct{ reason, want string }{
		{``, "absent"},
		{`,"finish_reason":null`, "absent"},
		{`,"finish_reason":""`, "absent"},
		{`,"finish_reason":"stop"`, "stop"},
		{`,"finish_reason":"tool_calls"`, "tool_calls"},
		{`,"finish_reason":"length"`, "length"},
		{`,"finish_reason":"content_filter"`, "content_filter"},
		{`,"finish_reason":"PRIVATE_FINISH_REASON_CANARY"`, "unknown"},
	} {
		response := []byte(`{"choices":[{"message":{"role":"assistant","content":"PRIVATE_PROSE_CANARY"}` + tc.reason + `}]}`)
		diagnostic := autopilotLiveDiagnose(request, response)
		if diagnostic.FinishReason != tc.want || strings.Contains(fmt.Sprintf("%+v", diagnostic), "PRIVATE_") {
			t.Fatal("finish reason escaped its closed diagnostic values", diagnostic)
		}
	}
}

func autopilotLiveDiagnosticResponse(t *testing.T, name, arguments string) []byte {
	t.Helper()
	return []byte(preparedProductJSON(t, map[string]any{"choices": []any{map[string]any{"finish_reason": "tool_calls", "message": map[string]any{"role": "assistant", "content": "PRIVATE_PROSE_CANARY", "reasoning_content": "PRIVATE_REASONING_CANARY", "tool_calls": []any{map[string]any{"id": "PRIVATE_AUTH_CANARY", "type": "function", "function": map[string]string{"name": name, "arguments": arguments}}}}}}}))
}

func TestAutopilotLiveDiagnosticsLocateNestedSchemaFailuresWithoutValues(t *testing.T) {
	const schema = `{"type":"object","properties":{"steps":{"type":"array","items":{"type":"object","properties":{"id":{"type":"string","pattern":"^[a-f0-9-]{36}$"},"objective":{"type":"string"},"input":{"type":"object","properties":{"input_sources":{"type":"array","items":{"type":"object","properties":{"id":{"type":"string","enum":["PRIVATE_EXPECTED_CANARY"]},"kind":{"type":"string","enum":["snapshot"]}},"required":["id","kind"],"additionalProperties":false}}},"required":["input_sources"],"additionalProperties":false}},"required":["id","objective","input"],"additionalProperties":false}}},"required":["steps"],"additionalProperties":false}`
	const base = `{"steps":[{"id":"11111111-1111-4111-8111-111111111111","objective":"PRIVATE_VALUE_CANARY","input":{"input_sources":[{"kind":"snapshot","id":"PRIVATE_EXPECTED_CANARY"}]}}]}`
	for _, test := range []struct {
		name, arguments, path, category string
	}{
		{"pattern", strings.Replace(base, "11111111-1111-4111-8111-111111111111", "PRIVATE_ID_CANARY", 1), "steps[].id", "pattern"},
		{"enum", strings.Replace(base, "PRIVATE_EXPECTED_CANARY", "PRIVATE_ACTUAL_CANARY", 1), "steps[].input.input_sources[].id", "enum"},
		{"type", strings.Replace(base, `"PRIVATE_EXPECTED_CANARY"`, `null`, 1), "steps[].input.input_sources[].id", "type"},
		{"required", strings.Replace(base, `"objective":"PRIVATE_VALUE_CANARY",`, "", 1), "steps[].objective", "required"},
		{"extra", strings.Replace(base, `"objective":`, `"PRIVATE_FIELD_CANARY":true,"objective":`, 1), "steps[]", "additional_properties"},
	} {
		t.Run(test.name, func(t *testing.T) {
			diagnostic := autopilotLiveDiagnoseTool("propose_plan", "synthetic", test.arguments, []byte(schema))
			if diagnostic.SchemaValid || !diagnostic.ArgumentsValid || diagnostic.IssuesTruncated || len(diagnostic.SchemaIssues) != 1 || diagnostic.SchemaIssues[0] != (autopilotLiveSchemaIssue{test.path, test.category}) {
				t.Fatal("nested schema failure was not localized with closed metadata", diagnostic)
			}
			if strings.Contains(fmt.Sprintf("%+v", diagnostic), "PRIVATE_") {
				t.Fatal("nested diagnostic retained values, expected choices or arbitrary fields")
			}
		})
	}
	const privateSchema = `{"type":"object","properties":{"steps":{"type":"array","items":{"type":"object","properties":{"PRIVATE_SCHEMA_CANARY":{"type":"integer"}}}}}}`
	diagnostic := autopilotLiveDiagnoseTool("propose_plan", "synthetic", `{"steps":[{"PRIVATE_SCHEMA_CANARY":"PRIVATE_VALUE_CANARY"}]}`, []byte(privateSchema))
	if len(diagnostic.SchemaIssues) != 1 || diagnostic.SchemaIssues[0] != (autopilotLiveSchemaIssue{"unknown_path", "type"}) || strings.Contains(fmt.Sprintf("%+v", diagnostic), "PRIVATE_") {
		t.Fatal("unknown nested schema property entered a diagnostic path", diagnostic)
	}
}

func TestAutopilotLiveSchemaIssuesBoundTraversalAndOutput(t *testing.T) {
	root := &jsonschema.ValidationError{SchemaURL: "PRIVATE_SCHEMA_CANARY", ErrorKind: &kind.Schema{Location: "PRIVATE_SCHEMA_CANARY"}}
	for index := range 200 {
		root.Causes = append(root.Causes, &jsonschema.ValidationError{InstanceLocation: []string{"steps", strconv.Itoa(index), "id"}, ErrorKind: &kind.Enum{Got: "PRIVATE_VALUE_CANARY", Want: []any{"PRIVATE_EXPECTED_CANARY"}}})
	}
	issues, truncated := autopilotLiveSchemaIssues(root)
	if !truncated || len(issues) != 1 || issues[0] != (autopilotLiveSchemaIssue{"steps[].id", "enum"}) || strings.Contains(fmt.Sprint(issues), "PRIVATE_") {
		t.Fatal("schema issue traversal was not bounded or indices were retained", issues, truncated)
	}
	root.Causes = nil
	for _, field := range []string{"snapshot_id", "view", "offset", "limit", "answer", "schema_version", "outcome", "summary", "data", "limitations", "questions", "version", "constraints_ref", "steps", "plan_version", "step_id", "finding_ref"} {
		root.Causes = append(root.Causes, &jsonschema.ValidationError{InstanceLocation: []string{field}, ErrorKind: &kind.Type{Got: "PRIVATE_TYPE_CANARY", Want: []string{"PRIVATE_EXPECTED_CANARY"}}})
	}
	issues, truncated = autopilotLiveSchemaIssues(root)
	if !truncated || len(issues) != 16 || strings.Contains(fmt.Sprint(issues), "PRIVATE_") {
		t.Fatal("schema issue output exceeded its finite limit", issues, truncated)
	}
	for _, test := range []struct {
		location []string
		path     string
	}{
		{nil, "$"},
		{[]string{"steps", "23", "depends_on", "4"}, "steps[].depends_on[]"},
		{[]string{"steps", "PRIVATE_INDEX_CANARY", "id"}, "unknown_path"},
		{[]string{"steps", "0", "PRIVATE_FIELD_CANARY"}, "unknown_path"},
		{[]string{"steps", "0", "id", "PRIVATE_FIELD_CANARY"}, "unknown_path"},
	} {
		if got := autopilotLiveSchemaPath(test.location); got != test.path {
			t.Fatal("schema path was not normalized to a closed known location", got)
		}
	}
	if got, truncated := autopilotLiveSchemaIssues(errors.New("PRIVATE_ERROR_CANARY")); len(got) != 0 || truncated {
		t.Fatal("arbitrary error text entered schema diagnostics")
	}
}

func TestAutopilotLiveDiagnosticsBoundToolChoiceAndProposalFeedback(t *testing.T) {
	for _, test := range []struct {
		choice any
		want   string
	}{
		{"required", "required"},
		{"auto", "auto"},
		{"PRIVATE_CHOICE_CANARY", "unknown"},
		{map[string]any{"function": "PRIVATE_CHOICE_CANARY"}, "unknown"},
	} {
		for _, version := range []int{0, 1, 2, 3} {
			messages := []map[string]any{}
			for i := range 8 {
				messages = append(messages,
					map[string]any{"role": "assistant", "tool_calls": []any{map[string]any{"id": fmt.Sprint(i), "function": map[string]string{"name": "propose_plan"}}}},
					map[string]any{"role": "tool", "tool_call_id": fmt.Sprint(i), "content": `<untrusted>{"code":"IDENTITY_CONFLICT","message":"PRIVATE_FAILURE_CANARY"}</untrusted>`})
			}
			messages = append(messages, map[string]any{"role": "user", "content": `{"plan_version":1,"user_messages":[],"PRIVATE_FIELD_CANARY":"PRIVATE_VALUE_CANARY"}`})
			request, _ := json.Marshal(map[string]any{"messages": messages, "tool_choice": test.choice, "tools": []any{
				map[string]any{"function": map[string]any{"name": "get_task_context", "parameters": map[string]any{"type": "object", "properties": map[string]any{}}}},
				map[string]any{"function": map[string]any{"name": "propose_plan", "parameters": map[string]any{"type": "object", "properties": map[string]any{"version": map[string]any{"type": "integer"}}}}},
			}})
			diagnostic := autopilotLiveDiagnose(request, autopilotLiveDiagnosticResponse(t, "propose_plan", fmt.Sprintf(`{"version":%d}`, version)))
			if diagnostic.ToolChoice != test.want || len(diagnostic.ProposalFailures) != 6 || len(diagnostic.Calls) != 1 || diagnostic.Calls[0].ProposalVersion != []string{"older", "current", "next", "ahead"}[version] {
				t.Fatal("wire policy or relative proposal feedback missing", diagnostic)
			}
			for _, code := range diagnostic.ProposalFailures {
				if code != "IDENTITY_CONFLICT" {
					t.Fatal("proposal feedback misclassified", code)
				}
			}
			if strings.Contains(fmt.Sprintf("%+v", diagnostic), "PRIVATE_") {
				t.Fatal("wire diagnostic retained private content")
			}
		}
	}
}

func TestAutopilotLiveDiagnosticsCompareReportingDelegationWithoutValues(t *testing.T) {
	request := []byte(`{"messages":[{"role":"user","content":"{\"plan_version\":2,\"user_messages\":[],\"reporting_step_id\":\"PRIVATE_TARGET_CANARY\"}"}],"tools":[{"function":{"name":"get_task_context","parameters":{"type":"object","properties":{}}}},{"function":{"name":"delegate_role","parameters":{"type":"object","properties":{"plan_version":{"type":"integer"},"step_id":{"type":"string"}}}}}]}`)
	for _, test := range []struct{ args, version, target string }{
		{`{"plan_version":2,"step_id":"PRIVATE_TARGET_CANARY"}`, "current", "match"},
		{`{"plan_version":1,"step_id":"PRIVATE_OTHER_CANARY"}`, "older", "different"},
		{`{"plan_version":3,"step_id":"PRIVATE_TARGET_CANARY"}`, "next", "match"},
	} {
		diagnostic := autopilotLiveDiagnose(request, autopilotLiveDiagnosticResponse(t, "delegate_role", test.args))
		if len(diagnostic.Calls) != 1 || diagnostic.Calls[0].DelegateVersion != test.version || diagnostic.Calls[0].ReportingTarget != test.target || strings.Contains(fmt.Sprintf("%+v", diagnostic), "PRIVATE_") {
			t.Fatal("delegation comparison lost its binding or leaked actual IDs", diagnostic)
		}
	}
}
