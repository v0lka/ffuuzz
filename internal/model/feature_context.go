package model

// Feature context contains derived categories and measurements, never HTTP values.
// It is private to feature preparation; review snapshots persist extracted values.
type FindingFeatureContext struct {
	EndpointPattern string               `json:"endpoint_pattern,omitempty"`
	MutationType    string               `json:"mutation_type,omitempty"`
	Reproduction    *FeatureReproduction `json:"reproduction,omitempty"`
}

// Counts come from the same completed controlled proof as the selected candidate.
// Missing proof is represented by a nil pointer, not by a zero success rate.
type FeatureReproduction struct {
	Source        string `json:"source"`
	CompletedRuns int    `json:"completed_runs"`
	MatchedRuns   int    `json:"matched_runs"`
}
