package mutate

import (
	"slices"
	"testing"

	"ffuuzz/internal/model"
)

// Caller edits cannot change a prepared pipeline's settings or selected operators.
func TestPipelineKeepsPreparedSettingsAndResources(t *testing.T) {
	dictionary := NewDictionary()
	dictionary.AddGlobal("X-Campaign-Fixture", []string{"prepared-value"})
	cfg := model.MutationConfig{Headers: true, Header: []string{"dict_substitute"}, Intensity: 0.75, MaxHdrLen: 64}
	pipeline := NewPipeline(cfg, PipelineResources{Dictionary: dictionary})

	// The constructor owns resolved settings while the prepared dictionary stays usable.
	cfg.Header[0], cfg.Headers, cfg.Intensity, cfg.MaxHdrLen = "remove", false, 0, 1
	if pipeline.Intensity() != 0.75 {
		t.Fatal("caller changed the prepared intensity")
	}
	found := false
	for seed := int64(0); seed < 256; seed++ {
		result := pipeline.Mutate(protocolExchange("text/plain", "fixture"), newRNG(seed), 1)
		if !slices.Equal(result.Operators, []string{"header:dict_substitute"}) {
			t.Fatalf("caller changed the selected operator: %v", result.Operators)
		}
		found = found || slices.Contains(result.Exchange.Request.Headers["X-Campaign-Fixture"], "prepared-value")
	}
	if !found {
		t.Fatal("prepared dictionary was not used")
	}
}
