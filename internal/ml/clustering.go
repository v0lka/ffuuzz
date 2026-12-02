// Package ml implements bounded local algorithms without provider or file I/O.
package ml

import (
	"context"
	"errors"
	"math"
	"sort"
	"strings"
	"unicode"
)

const (
	AlgorithmVersion = "tfidf-spherical-kmeans-v1"
	TokenizerVersion = "unicode-letters-v1"
	MaxDocuments     = 200
	MaxBodyBytes     = 16 << 10
	MaxTerms         = 1024
	MaxTokens        = 2048
	MaxIterations    = 16
)

var ErrLimits = errors.New("clustering limits exceeded")

// Input order is canonicalized by the caller; no raw text enters Result.
type Document struct{ Body []byte }
type Result struct {
	Assignments       []int
	Distances         []float64
	Reasons           []string
	Sizes             []int
	Iterations        int
	VocabularySize    int
	VocabularyLimited bool
}

// Cluster uses TF-IDF and spherical k-means with a versioned deterministic seed.
func Cluster(ctx context.Context, docs []Document, k int, seed int64) (Result, error) {
	if len(docs) > MaxDocuments || k < 2 || k > 8 || seed < 0 || seed > math.MaxInt32 {
		return Result{}, ErrLimits
	}
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	r := Result{Assignments: make([]int, len(docs)), Distances: make([]float64, len(docs)), Reasons: make([]string, len(docs))}
	tokens := make([]map[string]int, len(docs))
	df := map[string]int{}
	n := 0
	for i, d := range docs {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		r.Assignments[i] = -1
		if len(d.Body) > MaxBodyBytes {
			return Result{}, ErrLimits
		}
		counts, limited := tokenize(d.Body)
		if limited {
			r.Reasons[i] = "TOKEN_LIMIT"
			continue
		}
		if len(counts) == 0 {
			r.Reasons[i] = "NO_TERMS"
			continue
		}
		tokens[i] = counts
		n++
		for t := range counts {
			df[t]++
		}
	}
	// Stable document-frequency selection bounds vectors without leaking terms.
	terms := make([]string, 0, len(df))
	for t := range df {
		terms = append(terms, t)
	}
	sort.Slice(terms, func(i, j int) bool {
		if df[terms[i]] != df[terms[j]] {
			return df[terms[i]] > df[terms[j]]
		}
		return terms[i] < terms[j]
	})
	r.VocabularyLimited = len(terms) > MaxTerms
	terms = terms[:min(len(terms), MaxTerms)]
	r.VocabularySize = len(terms)
	// Iterating the sorted vocabulary also fixes floating-point summation order.
	vectors := make([][]float64, len(docs))
	usable := []int{}
	for i, counts := range tokens {
		if counts == nil {
			continue
		}
		v := make([]float64, len(terms))
		for j, t := range terms {
			if c := counts[t]; c > 0 {
				v[j] = (1 + math.Log(float64(c))) * (1 + math.Log(float64(n+1)/float64(df[t]+1)))
			}
		}
		if !normalize(v) {
			r.Reasons[i] = "NO_SELECTED_TERMS"
			continue
		}
		vectors[i] = v
		usable = append(usable, i)
	}
	if len(usable) < 3 {
		for _, i := range usable {
			r.Reasons[i] = "TOO_FEW_RESPONSES"
		}
		return r, nil
	}
	// Seeded farthest-first initialization avoids empty duplicate centroids.
	first := usable[int(uint64(seed)%uint64(len(usable)))]
	centers := [][]float64{append([]float64(nil), vectors[first]...)}
	for len(centers) < k {
		best, bestDist := -1, 1e-12
		for _, i := range usable {
			d := 2.0
			for _, c := range centers {
				d = math.Min(d, distance(vectors[i], c))
			}
			if d > bestDist {
				best, bestDist = i, d
			}
		}
		if best < 0 {
			break
		}
		centers = append(centers, append([]float64(nil), vectors[best]...))
	}
	if len(centers) < 2 {
		for _, i := range usable {
			r.Reasons[i] = "INDISTINGUISHABLE_RESPONSES"
		}
		return r, nil
	}
	for step := 0; step < MaxIterations; step++ {
		if err := ctx.Err(); err != nil {
			return Result{}, err
		}
		changed := false
		sums := make([][]float64, len(centers))
		sizes := make([]int, len(centers))
		for j := range sums {
			sums[j] = make([]float64, len(terms))
		}
		for _, i := range usable {
			cluster, d := 0, 2.0
			for j, c := range centers {
				if next := distance(vectors[i], c); next < d {
					cluster, d = j, next
				}
			}
			if r.Assignments[i] != cluster {
				changed = true
			}
			r.Assignments[i] = cluster
			sizes[cluster]++
			for j, x := range vectors[i] {
				sums[cluster][j] += x
			}
		}
		for j := range centers {
			if sizes[j] > 0 {
				normalize(sums[j])
				centers[j] = sums[j]
			}
		}
		r.Iterations = step + 1
		if !changed {
			break
		}
	}
	// Canonical cluster numbers follow first member order, independent of centers.
	canonical := map[int]int{}
	for _, i := range usable {
		old := r.Assignments[i]
		id, ok := canonical[old]
		if !ok {
			id = len(canonical)
			canonical[old] = id
			r.Sizes = append(r.Sizes, 0)
		}
		r.Assignments[i] = id
		r.Sizes[id]++
		r.Distances[i] = distance(vectors[i], centers[old])
	}
	if len(r.Sizes) < 2 {
		for _, i := range usable {
			r.Assignments[i] = -1
			r.Distances[i] = 0
			r.Reasons[i] = "INDISTINGUISHABLE_RESPONSES"
		}
		r.Sizes = nil
	}
	return r, nil
}

func tokenize(body []byte) (map[string]int, bool) {
	counts := map[string]int{}
	count := 0
	for _, word := range strings.FieldsFunc(strings.ToLower(string(body)), func(r rune) bool { return !unicode.IsLetter(r) }) {
		if len(word) < 2 || len(word) > 48 {
			continue
		}
		count++
		if count > MaxTokens {
			return nil, true
		}
		counts[word]++
	}
	return counts, false
}
func normalize(v []float64) bool {
	norm := 0.0
	for _, x := range v {
		norm += x * x
	}
	if norm == 0 {
		return false
	}
	norm = math.Sqrt(norm)
	for i := range v {
		v[i] /= norm
	}
	return true
}
func distance(a, b []float64) float64 {
	dot := 0.0
	for i, x := range a {
		dot += x * b[i]
	}
	return math.Max(0, math.Min(2, 1-dot))
}
