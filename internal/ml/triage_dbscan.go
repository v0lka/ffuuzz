package ml

import (
	"context"
	"math"

	"ffuuzz/internal/model"
)

// The caller verifies a common pinned provider and canonical finding-ID ordering.
func ClusterFindingEmbeddings(ctx context.Context, vectors [][]float64, eps float64, minSamples int) (model.MLDBSCANResult, error) {
	if len(vectors) > 200 || !triageFinite(eps) || eps <= 0 || eps > 1 || minSamples < 2 || minSamples > 200 {
		return model.MLDBSCANResult{}, ErrTriageLimits
	}
	if err := ctx.Err(); err != nil {
		return model.MLDBSCANResult{}, err
	}
	r := model.MLDBSCANResult{SchemaVersion: 1, AlgorithmVersion: TriageDBSCANVersion, State: "ready", Epsilon: eps, MinSamples: minSamples, Assignments: make([]int, len(vectors)), Core: make([]bool, len(vectors)), Sizes: []int{}}
	normalized := make([][]float64, len(vectors))
	for i, v := range vectors {
		if err := ctx.Err(); err != nil {
			return model.MLDBSCANResult{}, err
		}
		if i == 0 {
			r.Dimension = len(v)
		}
		n, err := NormalizeEmbedding(v, r.Dimension)
		if err != nil {
			return model.MLDBSCANResult{}, ErrTriageFeatures
		}
		normalized[i] = n
		r.Assignments[i] = -1
	}
	if len(vectors) < 2 {
		r.State = "insufficient_data"
		r.ReasonCode = "INSUFFICIENT_EMBEDDINGS"
		r.Noise = len(vectors)
		return r, nil
	}
	neighbors := make([][]bool, len(vectors))
	counts := make([]int, len(vectors))
	for i := range vectors {
		neighbors[i] = make([]bool, len(vectors))
	}
	// A symmetric neighborhood includes each point itself, as standard DBSCAN.
	for i := range normalized {
		if err := ctx.Err(); err != nil {
			return model.MLDBSCANResult{}, err
		}
		for j := i; j < len(normalized); j++ {
			// Squared chord length avoids cancellation for identical unit vectors.
			distance := 0.0
			for k, value := range normalized[i] {
				delta := value - normalized[j][k]
				distance += delta * delta / 2
			}
			if i == j || math.Min(2, distance) <= eps {
				neighbors[i][j], neighbors[j][i] = true, true
				counts[i]++
				if i != j {
					counts[j]++
				}
			}
		}
		r.Core[i] = counts[i] >= minSamples
	}
	// Build connected core components before assigning ambiguous border points.
	for i := range normalized {
		if err := ctx.Err(); err != nil {
			return model.MLDBSCANResult{}, err
		}
		if !r.Core[i] || r.Assignments[i] != -1 {
			continue
		}
		cluster := r.Clusters
		r.Clusters++
		r.Assignments[i] = cluster
		queue := []int{i}
		for head := 0; head < len(queue); head++ {
			for j := range normalized {
				if r.Core[j] && r.Assignments[j] == -1 && neighbors[queue[head]][j] {
					r.Assignments[j] = cluster
					queue = append(queue, j)
				}
			}
		}
	}
	for i := range normalized {
		if err := ctx.Err(); err != nil {
			return model.MLDBSCANResult{}, err
		}
		if r.Core[i] {
			continue
		}
		for j := range normalized {
			if r.Core[j] && neighbors[i][j] && (r.Assignments[i] < 0 || r.Assignments[j] < r.Assignments[i]) {
				r.Assignments[i] = r.Assignments[j]
			}
		}
	}
	r.Sizes = make([]int, r.Clusters)
	for _, cluster := range r.Assignments {
		if cluster < 0 {
			r.Noise++
		} else {
			r.Sizes[cluster]++
		}
	}
	return r, nil
}
