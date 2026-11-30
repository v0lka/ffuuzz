package triage

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

func rootCauseFixture() (*model.LLMRootCause, *model.FindingEvidence) {
	root := &model.LLMRootCause{Category: model.RootCauseDatabaseError, Confidence: .55, Summary: "A database error is possible; the cause is unverified.", Evidence: []model.RootCauseReference{{Source: "candidate_response.body.diagnostics[0]", Marker: "sqlstate"}}}
	evidence := &model.FindingEvidence{SchemaVersion: 3, State: "ready", CandidateResponse: &model.EvidenceResponse{Status: 500, Body: model.EvidenceBody{State: "values_omitted", Diagnostics: []string{"sqlstate"}}}, Limitations: []string{"live_controls_missing", "PRIVATE_LIMITATION"}}
	return root, evidence
}

// Real response projection retains only a finite diagnostic vocabulary.
func TestRootCauseDiagnosticVocabularyAndPrivateBody(t *testing.T) {
	for _, diagnostic := range diagnosticMarkers {
		t.Run(diagnostic.marker, func(t *testing.T) {
			encoded := base64.StdEncoding.EncodeToString([]byte("PRIVATE_STACK_PATH /Users/private/token " + strings.ToUpper(diagnostic.marker) + " PRIVATE_ERROR_MESSAGE"))
			body := evidenceBody(encoded, true)
			if !slices.Contains(body.Diagnostics, diagnostic.marker) || !body.Truncated {
				t.Fatal("missing literal or capture limitation")
			}
			data, _ := json.Marshal(body)
			if strings.Contains(string(data), "PRIVATE_") || strings.Contains(string(data), "/Users/") {
				t.Fatal("raw error content escaped the projection")
			}
			if diagnostic.category == model.RootCauseUnknown {
				return
			}
			root, evidence := rootCauseFixture()
			root.Category, root.Evidence[0].Marker = diagnostic.category, diagnostic.marker
			evidence.CandidateResponse.Body = model.EvidenceBody{State: "values_omitted", Diagnostics: []string{diagnostic.marker}}
			if _, err := PrepareRootCause(root, evidence); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Missing signals stay unknown, including high status codes and slow responses.
func TestRootCauseUnknownAndLegacyRemainDistinct(t *testing.T) {
	unknown := &model.LLMRootCause{Category: model.RootCauseUnknown, Summary: "The model must not turn this into a diagnosis"}
	out, err := PrepareRootCause(unknown, nil)
	if err != nil || out.State != "insufficient_evidence" || !out.Advisory || out.SchemaVersion != 1 || out.Confidence != 0 || len(out.Evidence) != 0 || out.Summary == unknown.Summary {
		t.Fatal("invalid unknown result", out, err)
	}
	if old, err := PrepareRootCause(nil, nil); old != nil || err != nil {
		t.Fatal("legacy absence was changed into a new model judgment")
	}
	var old model.LLMAnalysis
	if err := json.Unmarshal([]byte(`{"classification":"retained","severity":"LOW","description":"legacy"}`), &old); err != nil || old.RootCause != nil || old.Description != "legacy" {
		t.Fatal("legacy saved analysis no longer reads", err)
	}
	root, evidence := rootCauseFixture()
	evidence.CandidateResponse.Status = 503
	evidence.CandidateResponse.DurationMs = 99999
	evidence.CandidateResponse.Body.Diagnostics = nil
	if _, err := PrepareRootCause(root, evidence); !errors.Is(err, ErrInvalidRootCause) {
		t.Fatal("status or latency substituted for an error marker", err)
	}
}

// Reference existence, category compatibility and candidate identity are mandatory.
func TestRootCauseRejectsUnsupportedReferences(t *testing.T) {
	cases := []struct {
		name string
		edit func(*model.LLMRootCause, *model.FindingEvidence)
	}{
		{"invented_path", func(r *model.LLMRootCause, _ *model.FindingEvidence) { r.Evidence[0].Source = "/PRIVATE_FILE" }},
		{"wrong_index", func(r *model.LLMRootCause, _ *model.FindingEvidence) {
			r.Evidence[0].Source = "candidate_response.body.diagnostics[1]"
		}},
		{"wrong_marker", func(r *model.LLMRootCause, _ *model.FindingEvidence) { r.Evidence[0].Marker = "sql syntax" }},
		{"wrong_category", func(r *model.LLMRootCause, _ *model.FindingEvidence) { r.Category = model.RootCauseResourceLimit }},
		{"generic_syntax", func(r *model.LLMRootCause, e *model.FindingEvidence) {
			r.Evidence[0].Marker = "syntax error"
			e.CandidateResponse.Body.Diagnostics[0] = "syntax error"
		}},
		{"request_only", func(r *model.LLMRootCause, _ *model.FindingEvidence) {
			r.Evidence[0].Source = "candidate_request.body.diagnostics[0]"
		}},
		{"historical_minimized", func(r *model.LLMRootCause, e *model.FindingEvidence) {
			e.OriginalResponse, e.CandidateResponse = e.CandidateResponse, nil
			r.Evidence[0].Source = "original_candidate_response.body.diagnostics[0]"
		}},
		{"control_only", func(r *model.LLMRootCause, e *model.FindingEvidence) {
			e.Samples = []model.EvidenceSample{{Role: "control_before", Outcome: "response", Status: 200, Body: e.CandidateResponse.Body}}
			r.Evidence[0].Source = "samples[0].body.diagnostics[0]"
		}},
		{"unreached_sample", func(r *model.LLMRootCause, e *model.FindingEvidence) {
			e.Samples = []model.EvidenceSample{{Role: "candidate", Outcome: "unreached", Status: 500, Body: e.CandidateResponse.Body}}
			r.Evidence[0].Source = "samples[0].body.diagnostics[0]"
		}},
		{"missing_capture", func(_ *model.LLMRootCause, e *model.FindingEvidence) { e.CandidateResponse.Body.State = "missing" }},
		{"invalid_status", func(_ *model.LLMRootCause, e *model.FindingEvidence) { e.CandidateResponse.Status = 0 }},
		{"not_ready", func(_ *model.LLMRootCause, e *model.FindingEvidence) { e.State = "insufficient_evidence" }},
		{"duplicate", func(r *model.LLMRootCause, _ *model.FindingEvidence) { r.Evidence = append(r.Evidence, r.Evidence[0]) }},
		{"unknown_confidence", func(r *model.LLMRootCause, _ *model.FindingEvidence) {
			r.Category = model.RootCauseUnknown
			r.Evidence = nil
		}},
		{"unknown_evidence", func(r *model.LLMRootCause, _ *model.FindingEvidence) {
			r.Category = model.RootCauseUnknown
			r.Confidence = 0
		}},
		{"unknown_category", func(r *model.LLMRootCause, _ *model.FindingEvidence) { r.Category = "PRIVATE_CATEGORY" }},
		{"nan", func(r *model.LLMRootCause, _ *model.FindingEvidence) { r.Confidence = math.NaN() }},
		{"infinite", func(r *model.LLMRootCause, _ *model.FindingEvidence) { r.Confidence = math.Inf(1) }},
		{"negative", func(r *model.LLMRootCause, _ *model.FindingEvidence) { r.Confidence = -.1 }},
		{"zero_hypothesis", func(r *model.LLMRootCause, _ *model.FindingEvidence) { r.Confidence = 0 }},
		{"too_large_confidence", func(r *model.LLMRootCause, _ *model.FindingEvidence) { r.Confidence = 1.1 }},
		{"summary_budget", func(r *model.LLMRootCause, _ *model.FindingEvidence) {
			r.Summary = strings.Repeat("a", MaxRootCauseSummaryBytes+1)
		}},
		{"summary_utf8_bytes", func(r *model.LLMRootCause, _ *model.FindingEvidence) { r.Summary = strings.Repeat("😀", 513) }},
		{"nul", func(r *model.LLMRootCause, _ *model.FindingEvidence) { r.Summary = "PRIVATE\x00TEXT" }},
		{"control_character", func(r *model.LLMRootCause, _ *model.FindingEvidence) { r.Summary = "PRIVATE\u009bTEXT" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root, evidence := rootCauseFixture()
			tc.edit(root, evidence)
			if _, err := PrepareRootCause(root, evidence); !errors.Is(err, ErrInvalidRootCause) || strings.Contains(err.Error(), "PRIVATE") {
				t.Fatal("unsupported hypothesis accepted or error leaked input", err)
			}
		})
	}
}

// Shared and partial observations stay visible without claiming mutation causality.
func TestRootCauseRetainsControlAndCaptureUncertainty(t *testing.T) {
	root, evidence := rootCauseFixture()
	evidence.Samples = []model.EvidenceSample{
		{Role: "control_before", Outcome: "response", Status: 500, Body: evidence.CandidateResponse.Body},
		{Role: "candidate", Outcome: "server_error", Status: 500, Body: evidence.CandidateResponse.Body},
	}
	evidence.Samples[1].Body.Truncated = true
	root.Evidence[0].Source = "samples[1].body.diagnostics[0]"
	before, _ := json.Marshal(evidence)
	out, err := PrepareRootCause(root, evidence)
	if err != nil || out.State != "hypothesis" || !out.Advisory || !slices.Contains(out.Limitations, "control_shares_diagnostic") || !slices.Contains(out.Limitations, "diagnostic_capture_incomplete") || !slices.Contains(out.Limitations, "live_controls_missing") || slices.Contains(out.Limitations, "PRIVATE_LIMITATION") {
		t.Fatal("lost uncertainty", out, err)
	}
	after, _ := json.Marshal(evidence)
	if string(before) != string(after) || root.State != "" || root.Advisory {
		t.Fatal("preparation mutated its inputs")
	}
	out.Evidence[0].Marker = "changed"
	if root.Evidence[0].Marker == "changed" {
		t.Fatal("references alias the provider output")
	}
}

// Repeated model-facing projection is stable and drops prose and invalid metadata.
func TestRootCauseRedactionIsFiniteAndIdempotent(t *testing.T) {
	root, evidence := rootCauseFixture()
	prepared, err := PrepareRootCause(root, evidence)
	if err != nil {
		t.Fatal(err)
	}
	prepared.Summary = "PRIVATE_MODEL_TEXT"
	prepared.Limitations = append(prepared.Limitations, "PRIVATE_LIMITATION")
	safe := RedactRootCause(prepared)
	data, _ := json.Marshal(safe)
	if safe == nil || strings.Contains(string(data), "PRIVATE_") || safe.Summary != "[redacted]" || !reflect.DeepEqual(safe, RedactRootCause(safe)) {
		t.Fatal("unsafe or unstable projection", string(data))
	}
	prepared.Evidence[0].Marker = "PRIVATE_MARKER"
	if RedactRootCause(prepared) != nil {
		t.Fatal("malformed saved hypothesis fell back to raw metadata")
	}
}
