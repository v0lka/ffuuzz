package ml

import (
	"context"
	"errors"
	"math"
	"math/rand"
)

const IsolationForestVersion = "iforest-v1"
const IsolationMinSamples = 32
const IsolationMaxSamples = 128
const isolationTrees = 64
const isolationSubsample = 64
const isolationMaxDimensions = 32

var ErrInsufficientSamples = errors.New("insufficient training samples")
var ErrDegenerateSamples = errors.New("degenerate training samples")
var ErrInvalidVector = errors.New("invalid numeric vector")

type isolationNode struct {
	feature     int
	split       float64
	size        int
	left, right *isolationNode
}

// IsolationForest retains numeric split rules, never requests or response text.
type IsolationForest struct {
	trees      []*isolationNode
	dimensions int
	correction float64
}

// FitIsolationForest implements random feature/range isolation with subsampling.
func FitIsolationForest(ctx context.Context, values [][]float64, seed int64) (*IsolationForest, error) {
	if len(values) < IsolationMinSamples {
		return nil, ErrInsufficientSamples
	}
	if len(values) > IsolationMaxSamples || len(values[0]) < 1 || len(values[0]) > isolationMaxDimensions {
		return nil, ErrLimits
	}
	dimensions := len(values[0])
	for _, v := range values {
		if !validVector(v, dimensions) {
			return nil, ErrInvalidVector
		}
	}
	if !variable(values) {
		return nil, ErrDegenerateSamples
	}
	n := min(len(values), isolationSubsample)
	depth := int(math.Ceil(math.Log2(float64(n))))
	rng := rand.New(rand.NewSource(seed))
	f := &IsolationForest{dimensions: dimensions, correction: pathCorrection(n)}
	for range isolationTrees {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		order := rng.Perm(len(values))
		sample := make([][]float64, n)
		for i := range sample {
			sample[i] = values[order[i]]
		}
		f.trees = append(f.trees, fitIsolationNode(sample, depth, rng))
	}
	return f, nil
}

// Score is the original normalized isolation path score; it is not confidence.
func (f *IsolationForest) Score(value []float64) (float64, error) {
	if f == nil || len(f.trees) == 0 || !validVector(value, f.dimensions) {
		return 0, ErrInvalidVector
	}
	length := 0.0
	for _, tree := range f.trees {
		node, depth := tree, 0
		for node.left != nil {
			if value[node.feature] < node.split {
				node = node.left
			} else {
				node = node.right
			}
			depth++
		}
		length += float64(depth) + pathCorrection(node.size)
	}
	return math.Pow(2, -length/float64(len(f.trees))/f.correction), nil
}

func fitIsolationNode(values [][]float64, depth int, rng *rand.Rand) *isolationNode {
	n := &isolationNode{size: len(values)}
	if depth <= 0 || len(values) <= 1 {
		return n
	}
	features := []int{}
	mins, maxs := make([]float64, len(values[0])), make([]float64, len(values[0]))
	for j := range values[0] {
		lo, hi := values[0][j], values[0][j]
		for _, v := range values[1:] {
			lo = math.Min(lo, v[j])
			hi = math.Max(hi, v[j])
		}
		mins[j], maxs[j] = lo, hi
		if lo < hi {
			features = append(features, j)
		}
	}
	if len(features) == 0 {
		return n
	}
	j := features[rng.Intn(len(features))]
	split := mins[j] + rng.Float64()*(maxs[j]-mins[j])
	if split <= mins[j] {
		split = math.Nextafter(mins[j], maxs[j])
	}
	left, right := [][]float64{}, [][]float64{}
	for _, v := range values {
		if v[j] < split {
			left = append(left, v)
		} else {
			right = append(right, v)
		}
	}
	if len(left) == 0 || len(right) == 0 {
		return n
	}
	n.feature, n.split = j, split
	n.left = fitIsolationNode(left, depth-1, rng)
	n.right = fitIsolationNode(right, depth-1, rng)
	return n
}
func validVector(v []float64, dimension int) bool {
	if len(v) != dimension {
		return false
	}
	for _, x := range v {
		if math.IsNaN(x) || math.IsInf(x, 0) || math.Abs(x) > 1e100 {
			return false
		}
	}
	return true
}
func variable(values [][]float64) bool {
	for _, v := range values[1:] {
		for j, x := range v {
			if x != values[0][j] {
				return true
			}
		}
	}
	return false
}
func pathCorrection(n int) float64 {
	if n <= 1 {
		return 0
	}
	h := 0.0
	for i := 1; i < n; i++ {
		h += 1 / float64(i)
	}
	return 2*h - 2*float64(n-1)/float64(n)
}
