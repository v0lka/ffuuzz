package ml

import (
	"context"
	"math"

	"ffuuzz/internal/model"
)

const EmbeddingVersion = "cosine-clean-centroid-v1"
const MaxEmbeddingBody = 8192
const MaxEmbeddingBatch = 16

// Providers validate local model identity on each batch; callers retain no text.
type EmbeddingProvider interface {
	Identity(context.Context) (model.EmbeddingIdentity, error)
	Embed(context.Context, []string) ([][]float64, error)
}
type ProviderError struct{ Code string }

func (e *ProviderError) Error() string {
	return e.Code
}

func NormalizeEmbedding(v []float64, dimension int) ([]float64, error) {
	if dimension < 32 || dimension > 4096 || !validVector(v, dimension) {
		return nil, ErrInvalidVector
	}

	norm := 0.0
	for _, x := range v {
		if math.Abs(x) > 1e6 {
			return nil, ErrInvalidVector
		}
		norm += x * x
	}

	if norm < 1e-24 || math.IsInf(norm, 0) {
		return nil, ErrInvalidVector
	}

	out := append([]float64(nil), v...)
	normalize(out)
	return out, nil
}
func FitEmbeddingCentroid(vectors [][]float64, dimension int) ([]float64, float64, error) {
	if dimension < 32 || dimension > 4096 {
		return nil, 0, ErrInvalidVector
	}
	if len(vectors) < 3 {
		return nil, 0, ErrInsufficientSamples
	}
	if len(vectors) > MaxEmbeddingBatch {
		return nil, 0, ErrLimits
	}

	mean := make([]float64, dimension)
	normal := [][]float64{}

	for _, v := range vectors {
		n, err := NormalizeEmbedding(v, dimension)
		if err != nil {
			return nil, 0, err
		}
		normal = append(normal, n)
		for j, x := range n {
			mean[j] += x
		}
	}

	center, err := NormalizeEmbedding(mean, dimension)
	if err != nil {
		return nil, 0, ErrDegenerateSamples
	}

	radius := 0.0
	for _, v := range normal {
		radius = math.Max(radius, distance(v, center))
	}
	return center, radius, nil
}
func EmbeddingDistance(v, center []float64) (float64, error) {
	center, err := NormalizeEmbedding(center, len(center))
	if err != nil {
		return 0, err
	}
	n, err := NormalizeEmbedding(v, len(center))
	if err != nil {
		return 0, err
	}
	return distance(n, center), nil
}
