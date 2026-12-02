package ml

import "ffuuzz/internal/model"

// Projected legacy rows contribute no observations for the nine added features.
func triageFeatureCoverage(rows []triageRow) model.MLTriageSplitFeatureCoverage {
	c := model.MLTriageSplitFeatureCoverage{Present: make(map[string]int, len(triageNewFeatureNames))}
	for _, name := range triageNewFeatureNames {
		c.Present[name] = 0
	}
	for _, row := range rows {
		if row.sample.Example.FeatureSchemaVersion == 1 {
			c.LegacyExamples++
			continue
		}
		c.CurrentExamples++
		for _, name := range triageNewFeatureNames {
			_, numeric := row.observation.numeric[name]
			_, categorical := row.observation.categorical[name]
			if numeric || categorical {
				c.Present[name]++
			}
		}
	}
	return c
}

// Fixed keys and support bounds keep public coverage factual and bounded.
func validTriageFeatureCoverage(c *model.MLTriageFeatureCoverage, counts model.MLTriageDatasetCounts) bool {
	if c == nil {
		return false
	}
	for i, split := range []model.MLTriageSplitFeatureCoverage{c.Train, c.Validation, c.Test} {
		examples := []int{counts.Train.Examples, counts.Validation.Examples, counts.Test.Examples}[i]
		if split.LegacyExamples < 0 || split.LegacyExamples > examples || split.CurrentExamples < 0 || split.CurrentExamples > examples || split.LegacyExamples+split.CurrentExamples != examples || len(split.Present) != len(triageNewFeatureNames) {
			return false
		}
		for _, name := range triageNewFeatureNames {
			n, exists := split.Present[name]
			if !exists || n < 0 || n > split.CurrentExamples {
				return false
			}
		}
		if split.Present["baseline_body_correlation"] > split.Present["baseline_body_pairs"] || split.Present["baseline_latency_correlation"] > split.Present["baseline_latency_pairs"] || split.Present["reproducibility_rate"] != split.Present["reproduction_completed_runs"] || split.Present["reproducibility_rate"] != split.Present["reproduction_matched_runs"] {
			return false
		}
	}
	return true
}
