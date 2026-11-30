package operations

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
)

// Repeated public projection keeps the signal that private evidence was omitted.
func TestSanitizeFindingPreservesCaptureOmission(t *testing.T) {
	input := model.Finding{Details: model.FindingDetails{FormalEvidence: &model.FormalEvidence{Samples: []model.FormalSample{{Response: &model.ResponseCapture{BodyB64: "c2VjcmV0", CapturedBytes: 6}}}}}}
	for range 3 {
		out, err := SanitizeFinding(input)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		var next model.Finding
		if err := json.Unmarshal(data, &next); err != nil {
			t.Fatal(err)
		}
		capture := next.Details.FormalEvidence.Samples[0].Response
		if !capture.BodyOmitted || capture.BodyB64 != "" || capture.CapturedBytes != 6 {
			t.Fatal(capture)
		}
		input = next
	}
}

// Exercise real detectors so private values cannot escape under derived names.
func TestRedactionHidesDerivedDetectorEvidence(t *testing.T) {
	const private = "PRIVATE_DERIVED_TRAFFIC_VALUE"
	original := model.RequestData{Method: "GET", Path: "/target", Query: "q=original"}
	controls := []replayer.ExchangeResult{{StatusCode: 200, RequestSent: true}, {StatusCode: 200, RequestSent: true}, {StatusCode: 200, RequestSent: true}}
	baseline := anomaly.LiveBaseline(controls, original, "https://target.test")
	mutated := original
	mutated.Query = "q=ffuuzz_marker"
	response := replayer.ExchangeResult{StatusCode: 200, RequestSent: true, RespHeaders: http.Header{"X-Debug-Token": {private}}, RespBody: []byte(private + " ffuuzz_marker")}
	header := (&anomaly.HeaderChangeDetector{}).Detect(model.Exchange{Request: mutated}, response, baseline, model.AnomalyConfig{DetectHeaderChanges: true})
	reflection := (&anomaly.ReflectionDetector{}).Detect(model.Exchange{Request: mutated}, response, baseline, model.AnomalyConfig{DetectReflections: true, ReflectionMarker: "ffuuzz_marker"})
	for name, hits := range map[string][]anomaly.AnomalyHit{"header": header, "reflection": reflection} {
		t.Run(name, func(t *testing.T) {
			if len(hits) != 1 {
				t.Fatalf("expected a detector hit, got %d", len(hits))
			}
			input := model.Finding{Type: hits[0].Type, Details: hits[0].Details}
			before, _ := json.Marshal(input)
			if !bytes.Contains(before, []byte(private)) {
				t.Fatal("fixture does not exercise private derived evidence")
			}
			out, err := SanitizeFinding(input)
			if err != nil {
				t.Fatal(err)
			}
			data, _ := json.Marshal(out)
			if bytes.Contains(data, []byte(private)) || bytes.Contains(data, []byte("ffuuzz_marker")) || out.Details.RuleID == "" || out.Details.HTTPStatus != 200 {
				t.Fatal("private evidence escaped or safe detector metadata was lost")
			}
			after, _ := json.Marshal(input)
			if !bytes.Equal(before, after) {
				t.Fatal("redaction changed the original finding")
			}
		})
	}
}

// Unknown detail fields must remain private when models acquire new metadata.
func TestRedactionProjectsFindingDetailsAtEveryNestingLevel(t *testing.T) {
	details := map[string]any{
		"http_status": 500, "observed_ms": json.Number("9007199254740993"), "rule_id": "latency",
		"baseline_header_value": "PRIVATE_OLD_HEADER", "observed_header_value": "PRIVATE_NEW_HEADER",
		"reflection_context": "PRIVATE_BODY_CONTEXT", "reflected_input": "PRIVATE_INPUT",
		"regex_pattern": "PRIVATE_REGEX", "new_json_keys": []string{"/PRIVATE_DYNAMIC_KEY"},
		"json_type_changes": []string{"/PRIVATE_DYNAMIC_KEY:string"}, "future_diagnostic": "PRIVATE_FUTURE_FIELD",
		"formal_evidence": map[string]any{"runs": 3, "matched_runs": 3, "samples": []any{map[string]any{
			"role": "candidate", "response": map[string]any{"body_b64": "PRIVATE_CAPTURE", "observed_bytes": 128},
		}}},
	}
	input := map[string]any{"finding": map[string]any{"details": details}, "artifact": map[string]any{"failure_criterion": map[string]any{"formal_details": details}}}
	before, _ := json.Marshal(input)
	out, err := SanitizeJSON(input)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("PRIVATE_")) || !bytes.Contains(out, []byte("9007199254740993")) || !bytes.Contains(out, []byte(`"matched_runs":3`)) || !bytes.Contains(out, []byte(`"observed_bytes":128`)) {
		t.Fatal("derived metadata leaked or numeric evidence was lost")
	}
	after, _ := json.Marshal(input)
	if !bytes.Equal(before, after) {
		t.Fatal("redaction changed the original nested data")
	}
	var decoded any
	// UseNumber preserves large integers across repeated boundary sanitization.
	decoder := json.NewDecoder(bytes.NewReader(out))
	decoder.UseNumber()
	if err := decoder.Decode(&decoded); err != nil {
		t.Fatal(err)
	}
	again, err := SanitizeJSON(decoded)
	if err != nil || !bytes.Equal(out, again) {
		t.Fatal("repeated redaction changed the public projection", err)
	}
}

// Malformed or unfamiliar detail shapes must not fall back to their raw text.
func TestRedactionFailsClosedForInvalidDetails(t *testing.T) {
	for _, details := range []any{nil, "PRIVATE_TEXT", []string{"PRIVATE_ARRAY"}, map[string]any{"observed_ms": "PRIVATE_NUMBER", "future_diagnostic": "PRIVATE_FUTURE"}} {
		out, err := SanitizeJSON(map[string]any{"details": details})
		if err != nil || bytes.Contains(out, []byte("PRIVATE_")) {
			t.Fatal("invalid detail shape escaped redaction", err)
		}
	}
	// Direct DTO callers receive the same projection as nested finding reads.
	details := model.FindingDetails{HTTPStatus: 500, ObservedHeaderValue: "PRIVATE_HEADER", ReflectionContext: "PRIVATE_BODY"}
	for _, input := range []any{details, &details} {
		out, err := SanitizeJSON(input)
		if err != nil || bytes.Contains(out, []byte("PRIVATE_")) || !bytes.Contains(out, []byte(`"http_status":500`)) {
			t.Fatal("direct finding details bypassed redaction", err)
		}
	}
}

// Replay hints and configured dictionaries are private even without secret keys.
func TestRedactionDropsReplayOnlyMetadata(t *testing.T) {
	input := map[string]any{
		"schema_hints":   []any{map[string]any{"name": "q", "enum": []string{"PRIVATE_ENUM"}}},
		"regex_patterns": []string{"PRIVATE_PATTERN"}, "from_regex": "PRIVATE_RULE",
		"diff_ignore_json_paths": []string{"/PRIVATE_POINTER"}, "xml_xxe_uri": "https://callback.test/?id=PRIVATE_CALLBACK",
		"reflection_marker": "PRIVATE_MARKER", "grammar_bnf": "root = 'PRIVATE_TERMINAL'",
		"header_dictionary":          map[string]any{"X-Trace": []string{"PRIVATE_DICTIONARY"}},
		"header_endpoint_dictionary": map[string]any{"/target": map[string]any{"X-Trace": []string{"PRIVATE_ENDPOINT_DICTIONARY"}}},
		"formal_extraction_rules":    []model.ExtractionRule{{Regex: "PRIVATE_EXTRACTION"}},
		"mutation_trace":             model.MutationTrace{RequestIDs: []string{"PRIVATE_TRACE"}},
		"baseline_header_value":      "PRIVATE_HEADER", "reflection_context": "PRIVATE_CONTEXT",
	}
	out, err := SanitizeJSON(input)
	if err != nil || strings.Contains(string(out), "PRIVATE_") {
		t.Fatal("private replay metadata escaped", err)
	}
}

func TestRedactionAllowListsAnomalySettings(t *testing.T) {
	// Legacy receipts can carry fields and shapes the current model cannot produce.
	config := json.RawMessage(`{"detect_diff":true,"detect_5xx":"PRIVATE_BOOL","latency_min_ms":9007199254740993,"response_size_percent":"PRIVATE_NUMBER","response_size_stddev":2.5,"status_code_whitelist":[200,"PRIVATE_CODE",{"code":"PRIVATE_OBJECT"},500],"diff_ignore_json_paths":["/PRIVATE_POINTER"],"future_rule_input":"PRIVATE_FUTURE"}`)
	input := map[string]any{"config": map[string]any{"anomaly": config}, "artifact": map[string]any{"formal_anomaly_config": config}}
	data, err := SanitizeJSON(input)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte("PRIVATE_")) || bytes.Count(data, []byte(`{"detect_diff":true,"latency_min_ms":9007199254740993,"response_size_stddev":2.5,"status_code_whitelist":[200,500]}`)) != 2 {
		t.Fatalf("unexpected public detector settings: %s", data)
	}
	again, err := SanitizeJSON(json.RawMessage(data))
	if err != nil || !bytes.Equal(data, again) {
		t.Fatal("repeated redaction changed the public settings", err)
	}
}
