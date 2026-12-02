package operations

import (
	"encoding/json"

	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
)

// Validate against retained bytes, even if a custom analyzer mutates its input.
func prepareAnalysisRootCause(a *model.LLMAnalysis, input []byte) (*model.LLMAnalysis, error) {
	if a.RootCause == nil {
		return a, nil
	}
	var evidence model.FindingEvidence
	if json.Unmarshal(input, &evidence) != nil {
		return nil, triage.ErrInvalidRootCause
	}
	out := *a
	var err error
	out.RootCause, err = triage.PrepareRootCause(a.RootCause, &evidence)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

// Keep a typed public shape without trusting arbitrary saved JSON or model prose.
func redactRootCause(value any) any {
	data, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	var root model.LLMRootCause
	if json.Unmarshal(data, &root) != nil {
		return nil
	}
	return triage.RedactRootCause(&root)
}
