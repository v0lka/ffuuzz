package model

import (
	"encoding/hex"
	"math"
	"regexp"
)

var mlPublicModel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`)

// SafeMLScore admits only the bounded numerical receipt, never replay inputs.
func SafeMLScore(input *MLScore) *MLScore {
	if input == nil || input.State != "ready" || input.Score == nil ||
		!finiteRange(*input.Score, 0, 2) || !finiteRange(input.Threshold, 0, 2) ||
		input.FeatureSchemaVersion != 1 || !mlDigest(input.ScopeSHA256) ||
		!mlDigest(input.InputSHA256) || input.MeasuredAt.IsZero() ||
		!input.ExpiresAt.After(input.MeasuredAt) {
		return nil
	}
	s := *input
	switch s.Detector {
	case "isolation_forest":
		if s.AlgorithmVersion != "iforest-v1" || s.Samples < 32 || s.Samples > 128 ||
			s.Seed < 0 || s.Seed > math.MaxInt32 || *s.Score > 1 || s.Threshold > 1 {
			return nil
		}
		s.Model, s.ModelDigest, s.Dimension = "", "", 0
	case "embeddings":
		if s.AlgorithmVersion != "cosine-clean-centroid-v1" || s.Samples < 3 || s.Samples > 16 ||
			!mlPublicModel.MatchString(s.Model) || !mlDigest(s.ModelDigest) || s.Dimension < 32 || s.Dimension > 4096 {
			return nil
		}
	default:
		return nil
	}
	s.ReasonCode = ""
	s.Limitations = []string{"advisory_only", "real_labeled_quality_unverified"}
	value := *s.Score
	s.Score = &value
	return &s
}

func mlDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	b, err := hex.DecodeString(s)
	return err == nil && len(b) == 32
}
