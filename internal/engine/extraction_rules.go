package engine

import (
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
)

// replayExtractionRules restores the persisted order and keeps absent rules nil.
func replayExtractionRules(rules []model.ExtractionRule) []replayer.ExtractionRule {
	var result []replayer.ExtractionRule
	for _, rule := range rules {
		result = append(result, replayer.ExtractionRule(rule))
	}
	return result
}

// artifactExtractionRules snapshots the same replay policy for every finding type.
func artifactExtractionRules(rules []replayer.ExtractionRule) []model.ExtractionRule {
	var result []model.ExtractionRule
	for _, rule := range rules {
		result = append(result, model.ExtractionRule(rule))
	}
	return result
}
