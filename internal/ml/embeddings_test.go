package ml

import (
	"math"
	"testing"
)

func TestEmbeddingDistanceDoesNotDependOnCentroidMagnitude(t *testing.T) {
	vector := make([]float64, 32)
	vector[0] = 1
	for _, magnitude := range []float64{0.5, 1, 2} {
		center := make([]float64, len(vector))
		center[0] = magnitude
		score, err := EmbeddingDistance(vector, center)
		if err != nil || math.Abs(score) > 1e-12 {
			t.Fatal("identical directions differ after centroid scaling", magnitude, score, err)
		}
		if center[0] != magnitude {
			t.Fatal("distance mutated the caller's centroid")
		}
	}
	center := make([]float64, len(vector))
	center[1] = 0.5
	if score, err := EmbeddingDistance(vector, center); err != nil || math.Abs(score-1) > 1e-12 {
		t.Fatal("orthogonal vectors lost cosine distance", score, err)
	}
	if _, err := EmbeddingDistance(vector, make([]float64, len(vector))); err == nil {
		t.Fatal("zero centroid was accepted")
	}
}
