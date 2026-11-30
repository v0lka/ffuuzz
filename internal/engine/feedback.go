package engine

import (
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"
)

// SeedInterestTracker tracks per-seed response diversity for coverage-guided
// seed selection. Seeds that produce novel status codes, error messages, or
// findings receive higher interest scores and are prioritized by the task generator.
// It is safe for concurrent use from multiple worker goroutines.
type SeedInterestTracker struct {
	mu     sync.Mutex
	scores map[string]*seedStats // seedID → stats
}

type seedStats struct {
	interest    float64
	statusCodes map[int]int    // seen status → count
	errorSigs   map[string]int // error body signature → count
	shapeSigs   map[string]int // endpoint-scoped response shapes
	lastSeen    time.Time
}

// NewSeedInterestTracker creates an empty tracker.
func NewSeedInterestTracker() *SeedInterestTracker {
	return &SeedInterestTracker{
		scores: make(map[string]*seedStats),
	}
}

// RecordFinding boosts interest for a seed that produced a finding.
func (t *SeedInterestTracker) RecordFinding(seedID string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	stats := t.ensureSeed(seedID)
	stats.interest = min(64, stats.interest+5)
	stats.lastSeen = time.Now()
}

// GetInterest returns the current interest score for a seed (default 1.0).
func (t *SeedInterestTracker) GetInterest(seedID string) float64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	if stats, ok := t.scores[seedID]; ok {
		if stats.interest < 1.0 {
			return 1.0
		}
		return stats.interest
	}
	return 1.0
}

// NormalizedWeights returns a probability distribution for weighted random
// selection. Seeds with higher interest receive proportionally higher weight.
func (t *SeedInterestTracker) NormalizedWeights(seedIDs []string) []float64 {
	t.mu.Lock()
	defer t.mu.Unlock()

	weights := make([]float64, len(seedIDs))
	total := 0.0
	for i, id := range seedIDs {
		w := 1.0
		if stats, ok := t.scores[id]; ok && stats.interest > 0 {
			w = stats.interest
		}
		weights[i] = w
		total += w
	}
	if total > 0 {
		for i := range weights {
			weights[i] /= total
		}
	}
	return weights
}

// ensureSeed returns or creates stats for a seed (caller must hold mu).
func (t *SeedInterestTracker) ensureSeed(seedID string) *seedStats {
	if stats, ok := t.scores[seedID]; ok {
		return stats
	}
	stats := &seedStats{
		statusCodes: make(map[int]int),
		errorSigs:   make(map[string]int),
		shapeSigs:   make(map[string]int),
	}
	t.scores[seedID] = stats
	return stats
}

// Error novelty ignores volatile identifiers and echoed quoted inputs.
func errorSignature(body string) string {
	if len(body) == 0 || len(body) > maxNoveltyBody {
		return ""
	}
	var object map[string]any
	if json.Unmarshal([]byte(body), &object) == nil && object != nil {
		// Keep only diagnostic fields; changing user data is not a new error.
		selected := make(map[string]string)
		var visit func(map[string]any, string, int)
		visit = func(obj map[string]any, path string, depth int) {
			if depth > 8 || len(selected) >= 64 {
				return
			}
			keys := make([]string, 0, len(obj))
			for key := range obj {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				value := obj[key]
				if nested, ok := value.(map[string]any); ok {
					visit(nested, path+key+"/", depth+1)
					continue
				}
				switch strings.ToLower(key) {
				case "error", "message", "code", "type", "exception", "detail", "reason":
					if text, ok := value.(string); ok && len(selected) < 64 {
						selected[path+key] = noveltyVolatile.ReplaceAllString(noveltyQuoted.ReplaceAllString(text, "<value>"), "#")
					}
				}
			}
		}
		visit(object, "", 0)
		if len(selected) == 0 {
			return ""
		}
		data, _ := json.Marshal(selected)
		return noveltyDigest(string(data))
	}
	text := noveltyVolatile.ReplaceAllString(noveltyQuoted.ReplaceAllString(body, "<value>"), "#")
	return noveltyDigest(strings.Join(strings.Fields(text), " "))
}
