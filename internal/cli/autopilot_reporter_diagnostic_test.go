package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
)

// All fields returned to the log are fixed categories, flags or counts. The
// optional owned-fixture capture additionally retains the public typed result,
// never provider reasoning, request text, authorization or saved HTTP content.
type autopilotReporterDiagnostic struct {
	ReportReads, StepReads, DetailReads, EvidenceReads  int
	SummaryObserved, SummaryFieldsKnown                 bool
	SnapshotState                                       string
	ManifestComplete, CountsExact                       bool
	UniqueFindings, GapCount, Runs, SourceSteps         int
	ObservedFindings, AdvertisedSteps, ObservedSteps    int
	ObservedStepResults                                 int
	MoreFindings, AllAdvertisedStepsRead, DataOmitted   bool
	AllAdvertisedStepResultsRead                        bool
	HistoryTruncated                                    bool
	SourceGapCodes, ReadFailures                        []string
	ObservedStepOutcomes                                []string
	Outcome                                             string
	Limitations, Questions, Priorities, Recommendations int
	ResultTypedValid, ResultRefsObserved                bool
	ToolCatalogKnown                                    bool
}

type autopilotReporterCapture struct {
	Kind                   string                      `json:"kind"`
	HostValidationObserved bool                        `json:"host_validation_observed"`
	Observation            autopilotReporterDiagnostic `json:"observation"`
	StepRefs               []string                    `json:"step_refs"`
	ObservedStepRefs       []string                    `json:"observed_step_refs"`
	Result                 *contract.RoleResult        `json:"result"`
}

func autopilotLiveReporterDiagnostic(request, response []byte) (*autopilotReporterDiagnostic, error) {
	if len(request) > 1<<20 || len(response) > 1<<20 {
		return nil, errors.New("reporter diagnostic envelope exceeds limit")
	}
	var sent struct {
		Messages []struct {
			Role, Content string
			ToolCallID    string `json:"tool_call_id"`
			ToolCalls     []struct {
				ID       string
				Function struct{ Name string }
			} `json:"tool_calls"`
		}
		Tools []struct{ Function struct{ Name string } }
	}
	if json.Unmarshal(request, &sent) != nil {
		return nil, errors.New("reporter diagnostic request is invalid")
	}
	isReporter := false
	for _, tool := range sent.Tools {
		if tool.Function.Name == "get_task_context" {
			return nil, nil
		}
		isReporter = isReporter || tool.Function.Name == "get_task_report_input"
	}
	if !isReporter {
		return nil, nil
	}
	d := &autopilotReporterDiagnostic{SnapshotState: "unobserved", SourceGapCodes: []string{}, ReadFailures: []string{}, ObservedStepOutcomes: []string{}, ToolCatalogKnown: true}
	knownTools := append(policy.ToolNames("reporter"), "finish")
	seenTools := map[string]bool{}
	for _, tool := range sent.Tools {
		name := tool.Function.Name
		d.ToolCatalogKnown = d.ToolCatalogKnown && slices.Contains(knownTools, name) && !seenTools[name]
		seenTools[name] = true
	}
	d.ToolCatalogKnown = d.ToolCatalogKnown && seenTools["finish"]
	stepRefs, observedSteps, observedStepResults, findingRefs := map[string]bool{}, map[string]bool{}, map[string]bool{}, map[string]bool{}
	calls := map[string]string{}
	if len(sent.Messages) > 128 {
		d.HistoryTruncated = true
		sent.Messages = sent.Messages[:128]
	}
	for _, message := range sent.Messages {
		if message.Role == "assistant" {
			for _, call := range message.ToolCalls[:min(len(message.ToolCalls), 4)] {
				switch call.Function.Name {
				case "get_task_report_input", "get_step_result", "get_finding_detail", "get_finding_evidence":
					calls[call.ID] = call.Function.Name
				}
			}
		}
		if message.Role != "tool" || calls[message.ToolCallID] == "" {
			continue
		}
		start, end := strings.IndexByte(message.Content, '{'), strings.LastIndexByte(message.Content, '}')
		var page struct {
			Code     string
			Summary  json.RawMessage
			Findings []struct {
				Ref string `json:"finding_ref"`
			}
			StepRefs    []string `json:"step_refs"`
			Ref         string
			FindingRef  string `json:"finding_ref"`
			More        bool
			DataOmitted bool `json:"data_omitted"`
			Result      json.RawMessage
		}
		if start < 0 || end < start || end-start > 32<<10 || json.Unmarshal([]byte(message.Content[start:end+1]), &page) != nil {
			d.ReadFailures = appendReporterCode(d.ReadFailures, "invalid_tool_page")
			continue
		}
		if page.Code != "" {
			d.ReadFailures = appendReporterCode(d.ReadFailures, autopilotLiveFailureCode(page.Code))
			continue
		}
		switch calls[message.ToolCallID] {
		case "get_task_report_input":
			d.ReportReads++
			d.MoreFindings = page.More
			var s struct {
				State    string
				Manifest *bool    `json:"manifest_complete"`
				Exact    *bool    `json:"counts_exact"`
				Findings *int     `json:"unique_findings"`
				Gaps     *int     `json:"gap_count"`
				Runs     *int     `json:"run_count"`
				Steps    *int     `json:"step_count"`
				GapCodes []string `json:"gaps"`
			}
			if len(page.Summary) != 0 && json.Unmarshal(page.Summary, &s) == nil {
				d.SummaryObserved = true
				d.SnapshotState = reporterDiagnosticState(s.State)
				d.SummaryFieldsKnown = s.Manifest != nil && s.Exact != nil && reporterDiagnosticCount(s.Findings) && reporterDiagnosticCount(s.Gaps) && reporterDiagnosticCount(s.Runs) && reporterDiagnosticCount(s.Steps)
				if d.SummaryFieldsKnown {
					d.ManifestComplete, d.CountsExact = *s.Manifest, *s.Exact
					d.UniqueFindings, d.GapCount, d.Runs, d.SourceSteps = *s.Findings, *s.Gaps, *s.Runs, *s.Steps
				}
				for _, gap := range s.GapCodes[:min(16, len(s.GapCodes))] {
					d.SourceGapCodes = appendReporterCode(d.SourceGapCodes, reporterDiagnosticGap(gap))
				}
			}
			for _, ref := range page.StepRefs[:min(len(page.StepRefs), contract.MaxSteps)] {
				if reporterDiagnosticID(ref) {
					stepRefs[ref] = true
				}
			}
			for _, finding := range page.Findings[:min(len(page.Findings), 50)] {
				if reporterDiagnosticID(finding.Ref) {
					findingRefs[finding.Ref] = true
				}
			}
		case "get_step_result":
			d.StepReads++
			d.DataOmitted = d.DataOmitted || page.DataOmitted
			if reporterDiagnosticID(page.Ref) {
				observedSteps[page.Ref] = true
				if !page.DataOmitted && len(page.Result) != 0 && string(page.Result) != "null" {
					observedStepResults[page.Ref] = true
					var result struct{ Outcome string }
					if json.Unmarshal(page.Result, &result) == nil {
						outcome := result.Outcome
						if outcome != "ready" && outcome != "partial" && outcome != "needs_input" {
							outcome = "unknown"
						}
						d.ObservedStepOutcomes = appendReporterCode(d.ObservedStepOutcomes, outcome)
					}
				}
			}
		case "get_finding_detail":
			d.DetailReads++
			if reporterDiagnosticID(page.FindingRef) {
				findingRefs[page.FindingRef] = true
			}
		case "get_finding_evidence":
			d.EvidenceReads++
		}
	}
	d.ObservedFindings, d.AdvertisedSteps, d.ObservedSteps = len(findingRefs), len(stepRefs), len(observedSteps)
	d.ObservedStepResults = len(observedStepResults)
	d.AllAdvertisedStepsRead = d.SummaryObserved && !d.HistoryTruncated && !d.DataOmitted
	d.AllAdvertisedStepResultsRead = d.AllAdvertisedStepsRead
	for ref := range stepRefs {
		d.AllAdvertisedStepsRead = d.AllAdvertisedStepsRead && observedSteps[ref]
		d.AllAdvertisedStepResultsRead = d.AllAdvertisedStepResultsRead && observedStepResults[ref]
	}
	native := autopilotLiveDiagnose(request, response)
	if !d.ToolCatalogKnown || native.Role != "reporter" || len(native.Categories) != 0 || len(native.Calls) != 1 || native.Calls[0].Tool != "finish" || !native.Calls[0].SchemaValid || !native.Calls[0].CallIDValid || !native.Calls[0].RoleResultValid {
		return d, nil
	}
	var received struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct{ Function struct{ Arguments string } } `json:"tool_calls"`
			}
		}
	}
	if json.Unmarshal(response, &received) != nil {
		return d, nil
	}
	arguments := received.Choices[0].Message.ToolCalls[0].Function.Arguments
	var legacy struct{ Answer string }
	if json.Unmarshal([]byte(arguments), &legacy) == nil && legacy.Answer != "" {
		arguments = legacy.Answer
	}
	result, err := roles.ParseResult("reporter", arguments)
	if err != nil {
		return d, nil
	}
	decoded, err := roles.DecodeData("reporter", result.Data)
	data, validData := decoded.(*roles.ReporterData)
	if err != nil || !validData {
		return d, nil
	}
	d.ResultTypedValid, d.ResultRefsObserved = true, true
	d.Outcome, d.Limitations, d.Questions = result.Outcome, len(result.Limitations), len(result.Questions)
	d.Priorities, d.Recommendations = len(data.PriorityFindingIDs), len(data.Recommendations)
	for _, ref := range data.PriorityFindingIDs {
		d.ResultRefsObserved = d.ResultRefsObserved && findingRefs[ref]
	}
	for _, rec := range data.Recommendations {
		d.ResultRefsObserved = d.ResultRefsObserved && findingRefs[rec.FindingID]
	}
	dir := os.Getenv("FFUUZZ_LIVE_REPORTER_DIAGNOSTIC_DIR")
	if dir == "" {
		return d, nil
	}
	if os.Getenv("FFUUZZ_LIVE_AUTOPILOT_TEST") != "1" {
		return d, errors.New("reporter capture requires the owned live fixture")
	}
	capture := autopilotReporterCapture{Kind: "typed_reporter_candidate_v1", Observation: *d, Result: result, StepRefs: []string{}, ObservedStepRefs: []string{}}
	for ref := range stepRefs {
		capture.StepRefs = append(capture.StepRefs, ref)
	}
	for ref := range observedSteps {
		capture.ObservedStepRefs = append(capture.ObservedStepRefs, ref)
	}
	slices.Sort(capture.StepRefs)
	slices.Sort(capture.ObservedStepRefs)
	return d, writeReporterCapture(dir, capture)
}

func reporterDiagnosticID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.String() == value
}
func reporterDiagnosticCount(value *int) bool {
	return value != nil && *value >= 0 && *value <= 1_000_000_000
}
func appendReporterCode(codes []string, code string) []string {
	if len(codes) < 16 && !slices.Contains(codes, code) {
		return append(codes, code)
	}
	return codes
}
func reporterDiagnosticState(value string) string {
	switch value {
	case "draft", "planning", "ready", "running", "waiting_user", "stopping", "completed", "partial", "cancelled", "interrupted":
		return value
	default:
		return "unknown"
	}
}
func reporterDiagnosticGap(value string) string {
	switch value {
	case "input_unavailable", "constraints_unavailable", "unfinished_steps", "optional_steps_unfinished", "run_unavailable", "statistics_unavailable", "run_not_finished", "finding_manifest_limit", "evidence_output_limit", "evidence_incomplete", "attempt_source_unavailable", "attempt_incomplete", "policy_output_limit", "analysis_output_limit", "manifest_output_limit":
		return value
	default:
		return "unknown"
	}
}

func writeReporterCapture(dir string, capture autopilotReporterCapture) error {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return errors.New("reporter capture directory must be absolute")
	}
	before, err := os.Lstat(dir)
	if err != nil || !before.IsDir() || before.Mode().Perm() != 0700 {
		return errors.New("reporter capture directory must be private and nonsymlink")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return errors.New("reporter capture directory unavailable")
	}
	defer func() { _ = root.Close() }()
	after, err := root.Stat(".")
	if err != nil || !os.SameFile(before, after) {
		return errors.New("reporter capture directory changed")
	}
	raw, err := json.Marshal(capture)
	if err != nil || len(raw) > 64<<10 {
		return errors.New("reporter capture exceeds limit")
	}
	file, err := root.OpenFile("reporter-finish-"+uuid.NewString()+".json", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return errors.New("reporter capture could not be created")
	}
	_, writeErr := file.Write(raw)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		return errors.New("reporter capture could not be saved")
	}
	return nil
}

func TestReporterDiagnosticPrivateCaptureExcludesProviderAndSourceText(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FFUUZZ_LIVE_AUTOPILOT_TEST", "1")
	t.Setenv("FFUUZZ_LIVE_REPORTER_DIAGNOSTIC_DIR", dir)
	step := uuid.NewString()
	page := fmt.Sprintf(`{"summary":{"state":"running","manifest_complete":true,"counts_exact":true,"unique_findings":0,"gap_count":0,"run_count":0,"step_count":1,"goal":"PRIVATE_GOAL_CANARY","gaps":[]},"step_refs":[%q],"findings":[],"more":false}`, step)
	request, _ := json.Marshal(map[string]any{"tools": []any{map[string]any{"function": map[string]any{"name": "get_task_report_input", "parameters": map[string]any{"type": "object", "properties": map[string]any{}}}}, map[string]any{"function": map[string]any{"name": "finish", "parameters": json.RawMessage(`{"type":"object","properties":{"schema_version":{},"outcome":{},"summary":{},"data":{},"limitations":{},"questions":{}},"required":["schema_version","outcome","summary","data","limitations","questions"]}`)}}}, "messages": []any{map[string]any{"role": "user", "content": "PRIVATE_PROMPT_CANARY"}, map[string]any{"role": "assistant", "reasoning_content": "PRIVATE_REASONING_CANARY", "tool_calls": []any{map[string]any{"id": "fixture-read", "function": map[string]any{"name": "get_task_report_input"}}}}, map[string]any{"role": "tool", "tool_call_id": "fixture-read", "content": "<untrusted>" + page + "</untrusted>"}}})
	result := `{"schema_version":1,"outcome":"partial","summary":"PUBLIC_REPORT_SUMMARY","data":{"priority_finding_ids":[],"recommendations":[]},"limitations":["PUBLIC_LIMITATION"],"questions":[]}`
	response := autopilotLiveDiagnosticResponse(t, "finish", result)
	var envelope map[string]any
	_ = json.Unmarshal(response, &envelope)
	envelope["choices"].([]any)[0].(map[string]any)["message"].(map[string]any)["reasoning_content"] = "PRIVATE_RESPONSE_REASONING_CANARY"
	response, _ = json.Marshal(envelope)
	diagnostic, err := autopilotLiveReporterDiagnostic(request, response)
	if err != nil || diagnostic == nil || diagnostic.Outcome != "partial" || !diagnostic.ManifestComplete || !diagnostic.CountsExact || diagnostic.UniqueFindings != 0 || diagnostic.Limitations != 1 || diagnostic.AllAdvertisedStepsRead || !diagnostic.ResultRefsObserved {
		t.Fatal("wrong bounded Reporter observation", diagnostic, err)
	}
	if strings.Contains(fmt.Sprintf("%+v", diagnostic), "PUBLIC_") || strings.Contains(fmt.Sprintf("%+v", diagnostic), step) {
		t.Fatal("closed diagnostic exposed public result text or IDs")
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) != 1 {
		t.Fatal("capture missing", err)
	}
	info, err := files[0].Info()
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("capture not private", err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, files[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "PRIVATE_") || !strings.Contains(string(raw), "PUBLIC_LIMITATION") || !strings.Contains(string(raw), step) {
		t.Fatal("capture lost its public evidence or copied private input")
	}
	if _, err := autopilotLiveReporterDiagnostic(request, autopilotLiveDiagnosticResponse(t, "finish", `{"summary":"PRIVATE_INVALID_CANARY"}`)); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadDir(dir)
	if len(after) != 1 {
		t.Fatal("invalid finish was captured")
	}
	var foreign map[string]any
	_ = json.Unmarshal(request, &foreign)
	foreign["tools"] = append(foreign["tools"].([]any), map[string]any{"function": map[string]any{"name": "unrelated_tool"}})
	foreignRequest, _ := json.Marshal(foreign)
	foreignDiagnostic, err := autopilotLiveReporterDiagnostic(foreignRequest, response)
	if err != nil || foreignDiagnostic.ToolCatalogKnown || foreignDiagnostic.ResultTypedValid {
		t.Fatal("foreign tool catalog accepted for capture", err)
	}
	after, _ = os.ReadDir(dir)
	if len(after) != 1 {
		t.Fatal("foreign tool catalog was captured")
	}
	unsafe := filepath.Join(t.TempDir(), "symlink")
	if err := os.Symlink(dir, unsafe); err != nil {
		t.Fatal(err)
	}
	if err := writeReporterCapture(unsafe, autopilotReporterCapture{}); err == nil {
		t.Fatal("symlink capture directory accepted")
	}
}

func TestReporterDiagnosticUsesClosedSourceFlagsAndReadCoverage(t *testing.T) {
	t.Setenv("FFUUZZ_LIVE_REPORTER_DIAGNOSTIC_DIR", "")
	step, finding := uuid.NewString(), uuid.NewString()
	request := fmt.Appendf(nil, `{"tools":[{"function":{"name":"get_task_report_input"}},{"function":{"name":"get_step_result"}},{"function":{"name":"finish"}}],"messages":[
		{"role":"assistant","tool_calls":[{"id":"source","function":{"name":"get_task_report_input"}}]},
		{"role":"tool","tool_call_id":"source","content":%q},
		{"role":"assistant","tool_calls":[{"id":"step","function":{"name":"get_step_result"}}]},
		{"role":"tool","tool_call_id":"step","content":%q},
		{"role":"assistant","tool_calls":[{"id":"failure","function":{"name":"get_step_result"}}]},
		{"role":"tool","tool_call_id":"failure","content":"{\"code\":\"PRIVATE_FAILURE_CANARY\",\"message\":\"PRIVATE_MESSAGE_CANARY\"}"}]}`,
		fmt.Sprintf(`{"summary":{"state":"PRIVATE_STATE_CANARY","manifest_complete":false,"counts_exact":false,"unique_findings":3,"gap_count":2,"run_count":1,"step_count":1,"gaps":["unfinished_steps","PRIVATE_GAP_CANARY"]},"step_refs":[%q],"findings":[{"finding_ref":%q}],"more":true}`, step, finding),
		fmt.Sprintf(`{"ref":%q,"data_omitted":true,"summary":"PRIVATE_STEP_SUMMARY_CANARY","result":{"summary":"PRIVATE_RESULT_CANARY"}}`, step))
	d, err := autopilotLiveReporterDiagnostic(request, []byte(`{"choices":[]}`))
	if err != nil || d == nil || !d.SummaryFieldsKnown || d.ManifestComplete || d.CountsExact || !d.MoreFindings || !d.DataOmitted || d.AllAdvertisedStepsRead || d.AllAdvertisedStepResultsRead || d.ObservedStepResults != 0 || d.ObservedSteps != 1 || d.AdvertisedSteps != 1 || d.ObservedFindings != 1 || d.UniqueFindings != 3 || d.GapCount != 2 {
		t.Fatal("wrong incomplete-source observation", d, err)
	}
	if d.SnapshotState != "unknown" || !slices.Equal(d.SourceGapCodes, []string{"unfinished_steps", "unknown"}) || !slices.Equal(d.ReadFailures, []string{"UNKNOWN"}) || strings.Contains(fmt.Sprintf("%+v", d), "PRIVATE_") {
		t.Fatal("source values escaped closed categories", d)
	}
}

func TestReporterDiagnosticDistinguishesStepReadsFromResultReads(t *testing.T) {
	t.Setenv("FFUUZZ_LIVE_REPORTER_DIAGNOSTIC_DIR", "")
	for _, tc := range []struct {
		name, result, outcome string
		complete              bool
	}{
		{name: "missing", result: "null"},
		{name: "present", result: `{"outcome":"ready","summary":"PRIVATE_STEP_CANARY"}`, outcome: "ready", complete: true},
		{name: "unknown_outcome", result: `{"outcome":"PRIVATE_OUTCOME_CANARY"}`, outcome: "unknown", complete: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := uuid.NewString()
			source := fmt.Sprintf(`{"summary":{"state":"running"},"step_refs":[%q]}`, step)
			stepPage := fmt.Sprintf(`{"ref":%q,"result":%s}`, step, tc.result)
			request := fmt.Appendf(nil, `{"tools":[{"function":{"name":"get_task_report_input"}},{"function":{"name":"get_step_result"}},{"function":{"name":"finish"}}],"messages":[{"role":"assistant","tool_calls":[{"id":"source","function":{"name":"get_task_report_input"}}]},{"role":"tool","tool_call_id":"source","content":%q},{"role":"assistant","tool_calls":[{"id":"step","function":{"name":"get_step_result"}}]},{"role":"tool","tool_call_id":"step","content":%q}]}`, source, stepPage)
			d, err := autopilotLiveReporterDiagnostic(request, []byte(`{"choices":[]}`))
			if err != nil || !d.AllAdvertisedStepsRead || d.AllAdvertisedStepResultsRead != tc.complete || (d.ObservedStepResults == 1) != tc.complete {
				t.Fatal("step/result read coverage mismatch", d, err)
			}
			if tc.outcome != "" && !slices.Equal(d.ObservedStepOutcomes, []string{tc.outcome}) || strings.Contains(fmt.Sprintf("%+v", d), "PRIVATE_") {
				t.Fatal("step outcome escaped closed categories", d)
			}
		})
	}
}

func TestReporterDiagnosticRecognizesNativeCatalogSubsets(t *testing.T) {
	t.Setenv("FFUUZZ_LIVE_REPORTER_DIAGNOSTIC_DIR", "")
	for _, tc := range []struct {
		name  string
		tools []string
		known bool
	}{
		{name: "empty_manifest", tools: []string{"get_task_report_input", "get_step_result", "finish"}, known: true},
		{name: "finding_manifest", tools: append(policy.ToolNames("reporter"), "finish"), known: true},
		{name: "policy_subset", tools: []string{"get_task_report_input", "finish"}, known: true},
		{name: "missing_finish", tools: []string{"get_task_report_input", "get_step_result"}},
		{name: "duplicate", tools: []string{"get_task_report_input", "get_step_result", "get_step_result", "finish"}},
		{name: "unknown", tools: []string{"get_task_report_input", "unrelated_tool", "finish"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			catalog := []any{}
			for _, name := range tc.tools {
				catalog = append(catalog, map[string]any{"function": map[string]string{"name": name}})
			}
			request, err := json.Marshal(map[string]any{"tools": catalog, "messages": []any{}})
			if err != nil {
				t.Fatal(err)
			}
			diagnostic, err := autopilotLiveReporterDiagnostic(request, []byte(`{"choices":[]}`))
			if err != nil || diagnostic == nil || diagnostic.ToolCatalogKnown != tc.known || diagnostic.ResultTypedValid {
				t.Fatal("wrong Reporter subset classification", diagnostic, err)
			}
		})
	}
}
