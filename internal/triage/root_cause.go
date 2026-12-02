package triage

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"ffuuzz/internal/model"
)

// Fixed literals preserve error signals without copying stack paths or messages.
// A matched literal can be reflected input and never establishes causality.
var diagnosticMarkers = []struct{ marker, category string }{
	{"sql syntax", model.RootCauseDatabaseError},
	{"sqlstate", model.RootCauseDatabaseError},
	{"syntax error", model.RootCauseUnknown},
	{"stack trace", model.RootCauseDiagnosticDisclosure},
	{"traceback (most recent call last)", model.RootCauseDiagnosticDisclosure},
	{"panic:", model.RootCauseUnhandledException},
	{"nullpointerexception", model.RootCauseUnhandledException},
	{"external entity", model.RootCauseXMLProcessingError},
	{"xml parse error", model.RootCauseXMLProcessingError},
	{"xmlsyntaxerror", model.RootCauseXMLProcessingError},
	{"saxparseexception", model.RootCauseXMLProcessingError},
	{"json parse error", model.RootCauseJSONProcessingError},
	{"jsondecodeerror", model.RootCauseJSONProcessingError},
	{"jsonexception", model.RootCauseJSONProcessingError},
	{"outofmemoryerror", model.RootCauseResourceLimit},
	{"out of memory", model.RootCauseResourceLimit},
	{"too many open files", model.RootCauseResourceLimit},
	{"too many connections", model.RootCauseResourceLimit},
	{"maximum call stack size exceeded", model.RootCauseResourceLimit},
	{"upstream timed out", model.RootCauseUpstreamFailure},
	{"connection refused", model.RootCauseUpstreamFailure},
}

var ErrInvalidRootCause = errors.New("invalid or unsupported root-cause hypothesis")

const MaxRootCauseSummaryBytes = 2048
const MaxRootCauseReferences = 8

// Reference syntax addresses only bounded diagnostic arrays in the evidence view.
var rootCauseSource = regexp.MustCompile(`^(candidate_response|samples\[([0-9]|[1-5][0-9])\])\.body\.diagnostics\[([0-9]|[1-9][0-9])\]$`)

// PrepareRootCause validates a hypothesis against the exact accepted snapshot.
// Nil remains nil for historical analyses and custom analyzers without this field.
func PrepareRootCause(root *model.LLMRootCause, evidence *model.FindingEvidence) (*model.LLMRootCause, error) {
	if root == nil {
		return nil, nil
	}
	if !validRootCause(root) {
		return nil, ErrInvalidRootCause
	}
	out := *root
	out.SchemaVersion, out.Advisory = 1, true
	out.Evidence = append([]model.RootCauseReference{}, root.Evidence...)
	out.Limitations = rootCauseLimitations()
	if root.Category == model.RootCauseUnknown {
		out.State = "insufficient_evidence"
		out.Summary = "No supported error cause was established from the supplied evidence."
		return &out, nil
	}
	if evidence == nil || evidence.State != "ready" {
		return nil, ErrInvalidRootCause
	}

	// Requests, historical responses and absent captures cannot ground a cause.
	available := make(map[string]string)
	primary := make(map[string]bool)
	controls := make(map[string]bool)
	partial := make(map[string]bool)
	add := func(source string, body model.EvidenceBody, candidate bool) {
		if body.State != "values_omitted" && body.State != "shape_limit" {
			return
		}
		for i, marker := range body.Diagnostics {
			if i >= len(diagnosticMarkers) || diagnosticCategory(marker) == "" {
				continue
			}
			path := fmt.Sprintf("%s.body.diagnostics[%d]", source, i)
			available[path], primary[path] = marker, candidate
			partial[path] = body.Truncated
			if !candidate {
				controls[marker] = true
			}
		}
	}
	if evidence.CandidateResponse != nil && evidence.CandidateResponse.Status >= 100 && evidence.CandidateResponse.Status <= 599 {
		add("candidate_response", evidence.CandidateResponse.Body, true)
	}
	for i, sample := range evidence.Samples[:min(len(evidence.Samples), 60)] {
		if sample.Status < 100 || sample.Status > 599 || sample.Outcome != "response" && sample.Outcome != "server_error" {
			continue
		}
		switch sample.Role {
		case "candidate":
			add(fmt.Sprintf("samples[%d]", i), sample.Body, true)
		case "control_before", "control_after":
			add(fmt.Sprintf("samples[%d]", i), sample.Body, false)
		}
	}
	grounded, shared, truncated := false, false, false
	for _, ref := range root.Evidence {
		if available[ref.Source] != ref.Marker {
			return nil, ErrInvalidRootCause
		}
		grounded = grounded || primary[ref.Source]
		shared = shared || controls[ref.Marker]
		truncated = truncated || partial[ref.Source]
	}
	if !grounded {
		return nil, ErrInvalidRootCause
	}
	out.State = "hypothesis"
	if shared {
		out.Limitations = append(out.Limitations, "control_shares_diagnostic")
	}
	if truncated {
		out.Limitations = append(out.Limitations, "diagnostic_capture_incomplete")
	}
	// Preserve missing-control and capture limitations without copying arbitrary text.
	for _, limitation := range []string{"live_controls_missing", "live_control_full_bodies_unavailable", "request_was_minimized", "sample_limit"} {
		for _, known := range evidence.Limitations {
			if known == limitation {
				out.Limitations = append(out.Limitations, limitation)
				break
			}
		}
	}
	return &out, nil
}

// RedactRootCause admits only finite metadata and reference syntax to MCP views.
// Model prose and unrecognized saved fields never cross this projection.
func RedactRootCause(root *model.LLMRootCause) *model.LLMRootCause {
	if root == nil || root.SchemaVersion != 1 || !root.Advisory || !validRootCause(root) {
		return nil
	}
	out := *root
	out.State = "hypothesis"
	if root.Category == model.RootCauseUnknown {
		out.State = "insufficient_evidence"
	}
	out.Summary = "[redacted]"
	out.Evidence = append([]model.RootCauseReference{}, root.Evidence...)
	out.Limitations = rootCauseLimitations()
	for _, allowed := range []string{"control_shares_diagnostic", "diagnostic_capture_incomplete", "live_controls_missing", "live_control_full_bodies_unavailable", "request_was_minimized", "sample_limit"} {
		for _, actual := range root.Limitations {
			if actual == allowed {
				out.Limitations = append(out.Limitations, allowed)
				break
			}
		}
	}
	return &out
}

// Validate shape before looking up references; reject rather than clipping prose.
func validRootCause(root *model.LLMRootCause) bool {
	if len(root.Summary) > MaxRootCauseSummaryBytes || !utf8.ValidString(root.Summary) || strings.TrimSpace(root.Summary) == "" || math.IsNaN(root.Confidence) || math.IsInf(root.Confidence, 0) || root.Confidence < 0 || root.Confidence > 1 {
		return false
	}
	for _, r := range root.Summary {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return false
		}
	}
	if root.Category == model.RootCauseUnknown {
		return root.Confidence == 0 && len(root.Evidence) == 0
	}
	switch root.Category {
	case model.RootCauseDatabaseError, model.RootCauseXMLProcessingError, model.RootCauseJSONProcessingError, model.RootCauseUnhandledException, model.RootCauseResourceLimit, model.RootCauseUpstreamFailure, model.RootCauseDiagnosticDisclosure:
	default:
		return false
	}
	if root.Confidence == 0 || len(root.Evidence) == 0 || len(root.Evidence) > MaxRootCauseReferences {
		return false
	}
	seen := make(map[string]bool)
	for _, ref := range root.Evidence {
		match := rootCauseSource.FindStringSubmatch(ref.Source)
		if match == nil || seen[ref.Source] || diagnosticCategory(ref.Marker) != root.Category {
			return false
		}
		index, err := strconv.Atoi(match[3])
		if err != nil || index >= len(diagnosticMarkers) {
			return false
		}
		seen[ref.Source] = true
	}
	return true
}

func diagnosticCategory(marker string) string {
	for _, known := range diagnosticMarkers {
		if marker == known.marker {
			return known.category
		}
	}
	return ""
}

func rootCauseLimitations() []string {
	return []string{"advisory_only", "not_causal_proof", "diagnostic_markers_may_be_reflected", "raw_error_text_omitted"}
}

// Providers reject malformed output before grounding it in request evidence.
func ValidateRootCauseShape(root *model.LLMRootCause) error {
	if root == nil || !validRootCause(root) {
		return ErrInvalidRootCause
	}
	return nil
}
