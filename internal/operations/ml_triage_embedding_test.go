package operations

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
)

// Repeated JSON fields and missing features must not exhaust a small model.
func TestTriageEmbeddingViewBoundsExpandedEvidence(t *testing.T) {
	body := `{"items":[` + strings.TrimSuffix(strings.Repeat(`{"PRIVATE_KEY":"PRIVATE_VALUE"},`, 30), ",") + `]}`
	finding := &model.Finding{Type: model.FindingServerError, Method: "POST", Endpoint: "/target", MutationType: "json"}
	payload := &model.ArtifactPayload{Session: model.RecordingSession{Entries: []model.Exchange{{
		Request:  model.RequestData{Method: "POST", Path: "/target", BodyB64: base64.StdEncoding.EncodeToString([]byte(body))},
		Response: model.ResponseData{Status: 500, BodyB64: base64.StdEncoding.EncodeToString([]byte(body))},
	}}}}
	evidence := triage.BuildFindingEvidence(finding, payload)
	features := triage.ExtractFeaturesV2(evidence)
	before, _ := json.Marshal(features)
	input := triageEmbeddingText(evidence, features)
	if len(input) > 1024 || strings.Contains(input, "PRIVATE_") || !strings.Contains(input, `"kind":"object"`) || !strings.Contains(input, `"candidate_status":500`) {
		t.Fatal("embedding view expanded or lost semantic metadata", len(input))
	}
	// Changing the embedding view must never mutate the classifier observations.
	after, _ := json.Marshal(features)
	if string(before) != string(after) || input != triageEmbeddingText(evidence, features) {
		t.Fatal("embedding projection mutated features or changed on repeat")
	}
	evidence.CandidateResponse.Body.Diagnostics = []string{"sql syntax", "PRIVATE_UNKNOWN_DIAGNOSTIC"}
	input = triageEmbeddingText(evidence, features)
	if !strings.Contains(input, "sql syntax") || strings.Contains(input, "PRIVATE_") {
		t.Fatal("diagnostic vocabulary escaped its fixed markers")
	}
	// Every supported root kind stays distinct, with unavailable shape explicit.
	for shape, kind := range map[string]string{`{"array":[]}`: "array", `"string"`: "string", `"number"`: "number", `"boolean"`: "boolean", `"null"`: "null", "invalid": "unknown"} {
		evidence.CandidateResponse.Body.JSONShape = shape
		if !strings.Contains(triageEmbeddingText(evidence, features), `"kind":"`+kind+`"`) {
			t.Fatal("root shape lost", kind)
		}
	}
}
