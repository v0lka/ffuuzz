package mutate

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
)

// Private bindings are retained only with the explicitly saved input corpus.
type savedLLMPlan struct {
	Version int
	Prompt  string
	Targets []llmTargetDigest
	Batch   LLMPayloadBatch
	SHA256  string
}

// Export only the already validated plan, never a live provider or its credentials.
func (p *Pipeline) LLMPlanSnapshot() (json.RawMessage, error) {
	if p.llmM == nil {
		return nil, nil
	}
	if len(p.llmM.stored) == 0 || len(p.llmM.stored) > 64<<10 {
		return nil, errors.New("invalid saved LLM plan")
	}
	return append(json.RawMessage(nil), p.llmM.stored...), nil
}

// Rebuild target offsets from the retained corpus and revalidate every generated value.
func (b *LLMPlanBuilder) Restore(data []byte) (*LLMMutator, error) {
	invalid := errors.New("saved LLM plan does not match run inputs")
	if !b.cfg.Enabled || len(data) == 0 || len(data) > 64<<10 {
		return nil, invalid
	}
	var stored savedLLMPlan
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&stored); err != nil {
		return nil, invalid
	}
	if stored.Version != 1 || stored.Prompt != LLMPromptVersion || !reflect.DeepEqual(stored.Targets, b.targetDigests()) {
		return nil, invalid
	}
	plan, err := b.freeze(stored.Batch)
	if err != nil || plan.provenance.PlanSHA256 != stored.SHA256 {
		return nil, invalid
	}
	return plan, nil
}
