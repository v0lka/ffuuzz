package roles

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
)

const contractID = "aa1d8b41-15c9-47dd-aef5-a29eb3b7f7c6"

func contractInput(role string) Input {
	return Input{SchemaVersion: 1, TaskID: contractID, PlanVersion: 1, StepID: contractID, RoleID: role, Objective: "Inspect selected inputs", ConstraintsRef: contractID, Input: RoleInput{Sources: []Source{{Kind: "snapshot", ID: contractID}}}}
}

func encodeContract(t *testing.T, value any) []byte {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func contractData(role string) any {
	switch role {
	case "recon":
		return ReconData{OperationRefs: []string{contractID}, ExchangeRefs: []string{}, SetupDependencies: []SetupDependency{{OperationRef: contractID, DependsOn: []string{}}}, Coverage: Coverage{UsableOperationRefs: []string{contractID}, MissingInputs: []string{}}}
	case "fuzzer":
		return FuzzerData{OperationRefs: []string{contractID}, CampaignRefs: []string{contractID}, RunRefs: []string{contractID}, StatisticsRefs: []string{}, FindingRefs: []string{}, CompletionCondition: "run_terminal"}
	case "triage":
		return TriageData{FindingRefs: []string{contractID}, EvidenceRefs: []string{contractID}, AttemptRefs: []string{}, Assessments: []Assessment{{FindingRef: contractID, EvidenceRefs: []string{contractID}, Interpretation: "The supplied evidence needs manual review."}}}
	case "reporter":
		return ReporterData{PriorityFindingIDs: []string{contractID}, Recommendations: []Recommendation{{FindingID: contractID, Category: "manual_review", Comment: "Inspect the evidence."}}}
	default:
		panic("unknown fixture role")
	}
}

func contractResult(t *testing.T, role string) contract.RoleResult {
	t.Helper()
	return contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Prepared the result.", Data: encodeContract(t, contractData(role)), Limitations: []string{}, Questions: []string{}}
}

func TestRoleTaskGoalIsOptionalBoundedContext(t *testing.T) {
	input := contractInput("fuzzer")
	legacy := encodeContract(t, input)
	if strings.Contains(string(legacy), "task_goal") {
		t.Fatal("legacy input acquired a new serialized field")
	}
	for _, goal := range []string{"", "Use exactly 32 params-only checks", strings.Repeat("x", 4096), " ", strings.Repeat("x", 4097)} {
		input.TaskGoal = goal
		parsed, err := ParseInput("fuzzer", encodeContract(t, input))
		valid := goal == "" || goal != " " && len(goal) <= 4096
		if valid && (err != nil || parsed.TaskGoal != goal || parsed.Objective != input.Objective) || !valid && !errors.Is(err, contract.ErrInvalid) {
			t.Fatal("task goal changed input validation or objective", len(goal), err)
		}
	}
}

func TestContractRoleInputsAndResults(t *testing.T) {
	for _, role := range []string{"recon", "fuzzer", "triage", "reporter"} {
		t.Run(role, func(t *testing.T) {
			input := contractInput(role)
			parsedInput, err := ParseInput(role, encodeContract(t, input))
			if err != nil || parsedInput.StepID != contractID || ValidateInput(role, &input) != nil {
				t.Fatalf("input: %#v, %v", parsedInput, err)
			}
			if role == "fuzzer" && parsedInput.Input.CompletionCondition != "run_terminal" {
				t.Fatal("missing fuzzer condition did not default to terminal")
			}
			result := contractResult(t, role)
			parsedResult, err := ParseResult(role, string(encodeContract(t, result)))
			if err != nil || parsedResult.Outcome != "ready" || ValidateResult(role, &result) != nil {
				t.Fatalf("result: %#v, %v", parsedResult, err)
			}
			if _, err := DecodeData(role, parsedResult.Data); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestContractInputRejectsUntrustedShapeAndIdentity(t *testing.T) {
	valid := string(encodeContract(t, contractInput("recon")))
	cases := map[string]string{
		"duplicate":          strings.Replace(valid, `"schema_version":1`, `"schema_version":1,"schema_version":1`, 1),
		"unknown":            strings.Replace(valid, `"schema_version":1`, `"schema_version":1,"credential":"secret"`, 1),
		"case alias":         strings.Replace(valid, `"schema_version":1`, `"schema_version":1,"Schema_Version":1`, 1),
		"missing field":      strings.Replace(valid, `"plan_version":1,`, ``, 1),
		"wrong role":         strings.Replace(valid, `"role_id":"recon"`, `"role_id":"fuzzer"`, 1),
		"bad source kind":    strings.Replace(valid, `"kind":"snapshot"`, `"kind":"file"`, 1),
		"URL source":         strings.Replace(valid, `"id":"`+contractID+`"`, `"id":"https://secret.test"`, 1),
		"null input":         strings.Replace(valid, `"input":`+string(encodeContract(t, contractInput("recon").Input)), `"input":null`, 1),
		"null sources":       strings.Replace(valid, `"sources":[{"kind":"snapshot","id":"`+contractID+`"}]`, `"sources":null`, 1),
		"empty sources":      strings.Replace(valid, `"sources":[{"kind":"snapshot","id":"`+contractID+`"}]`, `"sources":[]`, 1),
		"missing nested id":  strings.Replace(valid, `,"id":"`+contractID+`"`, ``, 1),
		"condition on recon": strings.Replace(valid, `"sources":[`, `"completion_condition":"","sources":[`, 1),
		"zero plan":          strings.Replace(valid, `"plan_version":1`, `"plan_version":0`, 1),
		"blank objective":    strings.Replace(valid, `"objective":"Inspect selected inputs"`, `"objective":" "`, 1),
		"prose":              "Here is the input: " + valid,
		"trailing object":    valid + "{}",
		"invalid UTF8":       valid + string([]byte{0xff}),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseInput("recon", []byte(raw)); !errors.Is(err, contract.ErrInvalid) {
				t.Fatalf("accepted invalid input: %v", err)
			}
		})
	}
	for _, role := range []string{"", "planner", "shell"} {
		if _, err := ParseInput(role, []byte(valid)); !errors.Is(err, contract.ErrInvalid) {
			t.Fatal("accepted unknown child role", role)
		}
	}
	input := contractInput("recon")
	input.Input.Sources = append(input.Input.Sources, input.Input.Sources[0])
	if ValidateInput("recon", &input) == nil {
		t.Fatal("accepted duplicate source")
	}
	input = contractInput("reporter")
	input.Input.Sources[0].Kind = "step_result"
	if ValidateInput("reporter", &input) == nil {
		t.Fatal("reporter accepted a non-snapshot report input")
	}
}

func TestContractResultRejectsMalformedEnvelopeAndNestedData(t *testing.T) {
	valid := string(encodeContract(t, contractResult(t, "recon")))
	cases := map[string]string{
		"duplicate envelope":   strings.Replace(valid, `"outcome":"ready"`, `"outcome":"ready","outcome":"ready"`, 1),
		"duplicate data":       strings.Replace(valid, `"exchange_refs":[]`, `"exchange_refs":[],"exchange_refs":[]`, 1),
		"escaped duplicate":    strings.Replace(valid, `"exchange_refs":[]`, `"exchange_refs":[],"exchange\u005frefs":[]`, 1),
		"unknown envelope":     strings.Replace(valid, `"schema_version":1`, `"schema_version":1,"error":"secret"`, 1),
		"unknown data":         strings.Replace(valid, `"exchange_refs":[]`, `"exchange_refs":[],"shell":"secret"`, 1),
		"case alias data":      strings.Replace(valid, `"exchange_refs":[]`, `"exchange_refs":[],"Exchange_Refs":[]`, 1),
		"missing envelope":     strings.Replace(valid, `,"limitations":[]`, ``, 1),
		"null array":           strings.Replace(valid, `"limitations":[]`, `"limitations":null`, 1),
		"null nested array":    strings.Replace(valid, `"missing_inputs":[]`, `"missing_inputs":null`, 1),
		"missing nested":       strings.Replace(valid, `,"depends_on":[]`, ``, 1),
		"invalid nested ref":   strings.Replace(valid, `"operation_ref":"`+contractID+`"`, `"operation_ref":"foreign-path"`, 1),
		"missing bool schema":  strings.Replace(valid, `"schema_version":1`, `"schema_version":true`, 1),
		"server error outcome": strings.Replace(valid, `"outcome":"ready"`, `"outcome":"failed"`, 1),
		"partial without gap":  strings.Replace(valid, `"outcome":"ready"`, `"outcome":"partial"`, 1),
		"questionless input":   strings.Replace(valid, `"outcome":"ready"`, `"outcome":"needs_input"`, 1),
		"blank summary":        strings.Replace(valid, `"summary":"Prepared the result."`, `"summary":" \n "`, 1),
		"array envelope":       "[" + valid + "]",
		"prose":                "Result: " + valid,
		"trailing":             valid + " false",
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := ParseResult("recon", raw)
			if !errors.Is(err, contract.ErrInvalid) || strings.Contains(err.Error(), "secret") {
				t.Fatalf("invalid or leaking error: %v", err)
			}
		})
	}
}

func TestContractPartialAndNeedsInputDoNotInventExecutionReferences(t *testing.T) {
	data := FuzzerData{OperationRefs: []string{}, CampaignRefs: []string{}, RunRefs: []string{}, StatisticsRefs: []string{}, FindingRefs: []string{}, CompletionCondition: "run_terminal"}
	result := contractResult(t, "fuzzer")
	result.Data = encodeContract(t, data)
	if ValidateResult("fuzzer", &result) == nil {
		t.Fatal("ready fuzzer did not require execution references")
	}
	result.Outcome, result.Limitations = "partial", []string{"No run was accepted."}
	if ValidateResult("fuzzer", &result) != nil {
		t.Fatal("partial result required invented references")
	}
	result.Outcome, result.Questions = "needs_input", []string{"Which input should be selected?"}
	if ValidateResult("fuzzer", &result) != nil {
		t.Fatal("needs_input result required invented references")
	}
	data.CompletionCondition, data.PendingObservation = "run_started", true
	if _, err := DecodeData("fuzzer", encodeContract(t, data)); err != nil {
		t.Fatal("valid started condition rejected", err)
	}
	data.PendingObservation = false
	if _, err := DecodeData("fuzzer", encodeContract(t, data)); err == nil {
		t.Fatal("accepted missing pending observation")
	}
}

func TestContractTriageAttemptReferencesRemainBoundedCanonicalAndUnique(t *testing.T) {
	data := contractData("triage").(TriageData)
	data.AttemptRefs = []string{contractID}
	if _, err := DecodeData("triage", encodeContract(t, data)); err != nil {
		t.Fatal("syntax rejected an observed attempt reference", err)
	}
	for _, refs := range [][]string{nil, {"not-an-id"}, {strings.ToUpper(contractID)}, {contractID, contractID}, make([]string, 65)} {
		data.AttemptRefs = refs
		if _, err := DecodeData("triage", encodeContract(t, data)); !errors.Is(err, contract.ErrInvalid) {
			t.Fatal("accepted invalid attempt reference syntax", refs, err)
		}
	}
}

func TestContractReporterUsesBoundedGroundedRecommendationVocabulary(t *testing.T) {
	data := contractData("reporter").(ReporterData)
	for _, category := range []string{"verify_reproduction", "inspect_diagnostics", "review_error_handling", "collect_inputs", "manual_review"} {
		data.Recommendations[0].Category = category
		if _, err := DecodeData("reporter", encodeContract(t, data)); err != nil {
			t.Fatal(category, err)
		}
	}
	data.Recommendations[0].Category = "change_severity"
	if _, err := DecodeData("reporter", encodeContract(t, data)); err == nil {
		t.Fatal("accepted model-owned severity update")
	}
	data = contractData("reporter").(ReporterData)
	data.PriorityFindingIDs = []string{contractID, contractID}
	if _, err := DecodeData("reporter", encodeContract(t, data)); err == nil {
		t.Fatal("accepted duplicate priority")
	}
	data = contractData("reporter").(ReporterData)
	for len(data.Recommendations) < 17 {
		data.Recommendations = append(data.Recommendations, data.Recommendations[0])
	}
	if _, err := DecodeData("reporter", encodeContract(t, data)); err == nil {
		t.Fatal("accepted too many recommendations")
	}
}

func TestContractBoundsCountDecodedUTF8Bytes(t *testing.T) {
	result := contractResult(t, "recon")
	result.Summary = strings.Repeat("я", 2048)
	if ValidateResult("recon", &result) != nil {
		t.Fatal("rejected 4096-byte summary")
	}
	result.Summary += "я"
	if ValidateResult("recon", &result) == nil {
		t.Fatal("accepted overlong decoded summary")
	}
	result = contractResult(t, "recon")
	result.Limitations = []string{strings.Repeat("я", 1025)}
	if ValidateResult("recon", &result) == nil {
		t.Fatal("accepted overlong decoded limitation")
	}
	result = contractResult(t, "recon")
	if _, err := ParseResult("recon", string(encodeContract(t, result))+strings.Repeat(" ", maxRoleBytes)); err == nil {
		t.Fatal("accepted overlong original answer")
	}
	data := contractData("recon").(ReconData)
	data.OperationRefs = []string{}
	for i := range 65 {
		data.OperationRefs = append(data.OperationRefs, fmt.Sprintf("%08x-15c9-47dd-aef5-a29eb3b7f7c6", i))
	}
	if _, err := DecodeData("recon", encodeContract(t, data)); err == nil {
		t.Fatal("accepted overlong reference array")
	}
	if ValidateInput("recon", nil) == nil || ValidateResult("recon", nil) == nil {
		t.Fatal("accepted nil contract")
	}
}
