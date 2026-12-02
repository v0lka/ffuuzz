package llm

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"reflect"
	"strings"
	"time"
	"unicode/utf8"

	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
)

// Bound decoded model text independently from the HTTP envelope.
const maxAnalysisBytes = 64 << 10
const maxTextBytes = 32 << 10
const maxPromptBytes = 128 << 10

// parseAnalysisJSON accepts one complete object with exactly the agreed fields.
func parseAnalysisJSON(content string) (*model.LLMAnalysis, error) {
	if len(content) > maxAnalysisBytes || !utf8.ValidString(content) {
		return nil, errors.New("invalid llm analysis size or encoding")
	}
	fields, err := exactJSONObject(content, "classification", "severity", "confidence", "exploitability", "remediation", "description", "root_cause")
	if err != nil {
		return nil, err
	}
	root, err := parseRootCause(fields["root_cause"])
	if err != nil {
		return nil, err
	}

	// Decode each required value without case-insensitive struct field matching.
	var result llmResponseJSON
	for _, field := range []struct {
		name  string
		value *string
		limit int
	}{
		{"classification", &result.Classification, 512},
		{"severity", &result.Severity, 16},
		{"exploitability", &result.Exploitability, 8192},
		{"remediation", &result.Remediation, 8192},
		{"description", &result.Description, 8192},
	} {
		if json.Unmarshal(fields[field.name], field.value) != nil || strings.TrimSpace(*field.value) == "" || len(*field.value) > field.limit {
			return nil, errors.New("invalid llm analysis text field")
		}
	}
	if json.Unmarshal(fields["confidence"], &result.Confidence) != nil || math.IsNaN(result.Confidence) || math.IsInf(result.Confidence, 0) || result.Confidence < 0 || result.Confidence > 1 {
		return nil, errors.New("llm confidence must be a number between zero and one")
	}
	result.Severity = strings.ToUpper(strings.TrimSpace(result.Severity))
	switch model.Severity(result.Severity) {
	case model.SeverityCritical, model.SeverityHigh, model.SeverityMedium, model.SeverityLow, model.SeverityInfo:
	default:
		return nil, errors.New("invalid llm severity")
	}
	return &model.LLMAnalysis{
		Classification: result.Classification, Severity: model.Severity(result.Severity),
		Confidence: result.Confidence, Exploitability: result.Exploitability,
		Remediation: result.Remediation, Description: result.Description, RootCause: root,
		AnalyzedAt: time.Now().UTC(),
	}, nil
}

// Required nested objects use the same duplicate-key and exact-name policy.
func exactJSONObject(content string, names ...string) (map[string]json.RawMessage, error) {
	dec := json.NewDecoder(strings.NewReader(content))
	token, err := dec.Token()
	if err != nil || token != json.Delim('{') {
		return nil, errors.New("llm analysis must be a JSON object")
	}
	fields := make(map[string]json.RawMessage, len(names))
	allowed := make(map[string]bool, len(names))
	for _, name := range names {
		allowed[name] = true
	}
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			return nil, errors.New("invalid llm analysis object")
		}
		key, ok := token.(string)
		if !ok || fields[key] != nil {
			return nil, errors.New("duplicate llm analysis field")
		}
		if !allowed[key] {
			return nil, errors.New("unknown llm analysis field")
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil || string(value) == "null" {
			return nil, errors.New("invalid llm analysis field")
		}
		fields[key] = value
	}
	if _, err := dec.Token(); err != nil || len(fields) != len(names) {
		return nil, errors.New("incomplete llm analysis object")
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing data in llm analysis")
	}

	return fields, nil
}

// Model-owned fields exclude advisory status, version and local limitations.
func parseRootCause(data []byte) (*model.LLMRootCause, error) {
	fields, err := exactJSONObject(string(data), "category", "confidence", "summary", "evidence")
	if err != nil {
		return nil, err
	}
	root := &model.LLMRootCause{}
	if json.Unmarshal(fields["category"], &root.Category) != nil || json.Unmarshal(fields["confidence"], &root.Confidence) != nil || json.Unmarshal(fields["summary"], &root.Summary) != nil {
		return nil, triage.ErrInvalidRootCause
	}
	var refs []json.RawMessage
	if json.Unmarshal(fields["evidence"], &refs) != nil || len(refs) > triage.MaxRootCauseReferences {
		return nil, triage.ErrInvalidRootCause
	}
	root.Evidence = make([]model.RootCauseReference, 0, len(refs))
	for _, raw := range refs {
		refFields, err := exactJSONObject(string(raw), "source", "marker")
		if err != nil {
			return nil, err
		}
		var ref model.RootCauseReference
		if json.Unmarshal(refFields["source"], &ref.Source) != nil || json.Unmarshal(refFields["marker"], &ref.Marker) != nil {
			return nil, triage.ErrInvalidRootCause
		}
		root.Evidence = append(root.Evidence, ref)
	}
	return root, triage.ValidateRootCauseShape(root)
}

// Model text remains advisory and must fit storage and presentation budgets.
func checkedText(content string) (string, error) {
	if len(content) > maxTextBytes || !utf8.ValidString(content) || strings.TrimSpace(content) == "" {
		return "", errors.New("invalid llm text response")
	}
	return content, nil
}

// Reject oversized input before prompt builders allocate escaped JSON strings.
func checkPromptInput(value any) error {
	// Count raw strings first; escaping can then allocate only a bounded multiple.
	total := 0
	add := func(values ...string) bool {
		for _, s := range values {
			if !utf8.ValidString(s) || len(s) > maxPromptBytes-total {
				return false
			}
			total += len(s)
		}
		return true
	}
	var valid bool
	switch v := value.(type) {
	case triage.LLMAnalysisRequest:
		valid = add(v.FindingID, v.FindingType, v.Method, v.Endpoint, v.MutationType, v.MutationPayload, v.ResponseSnippet)
		nodes := 4096
		valid = valid && checkEvidenceInput(reflect.ValueOf(v.Evidence), add, &nodes, 0)
		if v.PreviousAnalysis != nil {
			a := v.PreviousAnalysis
			valid = valid && add(a.Classification, string(a.Severity), a.Exploitability, a.Remediation, a.Description, a.ModelUsed)
			valid = valid && checkEvidenceInput(reflect.ValueOf(a.RootCause), add, &nodes, 0)
		}
	case triage.LLMDescriptionRequest:
		valid = add(v.Classification, v.Endpoint, v.Severity, v.MutationType)
	case []triage.LLMReportInput:
		valid = len(v) <= 1000
		for i := 0; valid && i < len(v); i++ {
			f := v[i]
			valid = add(f.ID, f.Endpoint, f.Type, f.Severity, f.Classification, f.Description)
		}
	default:
		valid = false
	}
	if !valid {
		return errors.New("llm input exceeds prompt limit or has invalid encoding")
	}
	data, err := json.Marshal(value)
	if err != nil || len(data) > maxPromptBytes {
		return errors.New("llm input exceeds prompt limit")
	}
	return nil
}

// The evidence contract is a tree of typed structs and slices. Preflight every
// string and bound the tree before JSON escaping can allocate a large prompt.
func checkEvidenceInput(v reflect.Value, add func(...string) bool, nodes *int, depth int) bool {
	*nodes--
	if *nodes < 0 || depth > 16 {
		return false
	}
	switch v.Kind() {
	case reflect.Pointer:
		return v.IsNil() || checkEvidenceInput(v.Elem(), add, nodes, depth+1)
	case reflect.String:
		return add(v.String())
	case reflect.Struct:
		for i := 0; i < v.NumField(); i++ {
			if !checkEvidenceInput(v.Field(i), add, nodes, depth+1) {
				return false
			}
		}
	case reflect.Slice:
		if v.Len() > *nodes {
			return false
		}
		for i := 0; i < v.Len(); i++ {
			if !checkEvidenceInput(v.Index(i), add, nodes, depth+1) {
				return false
			}
		}
	}
	return true
}
