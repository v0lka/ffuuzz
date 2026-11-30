package operations

import (
	"encoding/json"
	"slices"

	"ffuuzz/internal/model"
)

// Clustering uses a compact semantic view; RF/ranking keep the full feature set.
// A versioned view avoids overflowing small local models with long missing lists
// and repeated JSON shapes. The provider still rejects overlong inputs intact.
func triageEmbeddingText(e *model.FindingEvidence, f *model.FindingFeatures) string {
	type summary struct {
		Version         int                  `json:"version"`
		FindingType     any                  `json:"finding_type,omitempty"`
		Method          any                  `json:"method,omitempty"`
		EndpointPattern any                  `json:"endpoint_pattern,omitempty"`
		MutationType    any                  `json:"mutation_type,omitempty"`
		CandidateStatus any                  `json:"candidate_status,omitempty"`
		ControlStatus   any                  `json:"control_status,omitempty"`
		Request         *triageEmbeddingBody `json:"request,omitempty"`
		Response        *triageEmbeddingBody `json:"response,omitempty"`
	}
	// Features come from the existing default-deny evidence extractor, not HTTP.
	s := summary{Version: 2, FindingType: f.Values["finding_type"], Method: f.Values["method"],
		EndpointPattern: f.Values["endpoint_pattern"], MutationType: f.Values["mutation_type"],
		CandidateStatus: f.Values["candidate_status"], ControlStatus: f.Values["control_status"]}
	if e.CandidateRequest != nil {
		s.Request = embeddingBody(e.CandidateRequest.Body)
	}
	if e.CandidateResponse != nil {
		s.Response = embeddingBody(e.CandidateResponse.Body)
	}
	b, _ := json.Marshal(s)
	return string(b)
}

// Root shape and fixed diagnostic markers retain meaning without JSON expansion.
type triageEmbeddingBody struct {
	State       string   `json:"state"`
	Kind        string   `json:"kind"`
	Truncated   bool     `json:"truncated,omitempty"`
	Diagnostics []string `json:"diagnostics,omitempty"`
}

func embeddingBody(b model.EvidenceBody) *triageEmbeddingBody {
	out := &triageEmbeddingBody{State: b.State, Kind: "unknown", Truncated: b.Truncated}
	var shape any
	if json.Unmarshal([]byte(b.JSONShape), &shape) == nil {
		switch s := shape.(type) {
		case map[string]any:
			if _, ok := s["object"]; ok {
				out.Kind = "object"
			} else if _, ok := s["array"]; ok {
				out.Kind = "array"
			}
		case string:
			if slices.Contains([]string{"string", "number", "boolean", "null"}, s) {
				out.Kind = s
			}
		}
	}
	for _, marker := range []string{"sql syntax", "sqlstate", "syntax error", "stack trace", "traceback (most recent call last)", "panic:", "nullpointerexception", "external entity"} {
		if slices.Contains(b.Diagnostics, marker) {
			out.Diagnostics = append(out.Diagnostics, marker)
		}
	}
	return out
}
