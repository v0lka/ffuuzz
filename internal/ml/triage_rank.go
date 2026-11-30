package ml

import (
	"context"
	"math"
	"math/rand"
	"sort"

	"ffuuzz/internal/model"
)

type triagePriorityPair struct{ high, low int }

func triagePriorityRows(rows []triageRow) []triageRow {
	out := []triageRow{}
	for _, row := range rows {
		if row.sample.Example.Priority != nil {
			out = append(out, row)
		}
	}
	return out
}

func triageRankerReason(train, validation, test []triageRow) string {
	for i, rows := range [][]triageRow{train, validation, test} {
		minimum, groups := 12, 4
		if i == 0 {
			minimum, groups = 32, 8
		}
		c := triageCounts(rows)
		if c.PriorityExamples < minimum || c.PriorityGroups < groups || c.PriorityLevels < 2 {
			return []string{"TRAIN_PRIORITY_SUPPORT", "VALIDATION_PRIORITY_SUPPORT", "TEST_PRIORITY_SUPPORT"}[i]
		}
	}
	return ""
}

// Reservoir sampling bounds comparable pairs without using holdout priorities.
func triageRankPairs(ctx context.Context, rows []triageRow, seed int64) ([]triagePriorityPair, error) {
	rng := rand.New(rand.NewSource(seed ^ 0x5f3759df))
	pairs := []triagePriorityPair{}
	seen := 0
	for i := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for j := i + 1; j < len(rows); j++ {
			pi, pj := *rows[i].sample.Example.Priority, *rows[j].sample.Example.Priority
			if pi == pj {
				continue
			}
			pair := triagePriorityPair{high: i, low: j}
			if pi < pj {
				pair.high, pair.low = j, i
			}
			seen++
			if len(pairs) < MaxTriagePairs {
				pairs = append(pairs, pair)
			} else if k := rng.Intn(seen); k < MaxTriagePairs {
				pairs[k] = pair
			}
		}
	}
	return pairs, nil
}

func triageDot(a, b []float64) float64 {
	sum := 0.0
	for i, x := range a {
		sum += x * b[i]
	}
	return sum
}

// Pairwise logistic learning uses explicit human queue order, independent of FP.
func fitTriageRanker(ctx context.Context, rows []triageRow, pairs []triagePriorityPair, iterations int, dimension int) ([]float64, error) {
	w := make([]float64, dimension)
	for range iterations {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		gradient := make([]float64, dimension)
		for i, pair := range pairs {
			if i%128 == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			hi, lo := rows[pair.high].x, rows[pair.low].x
			dot := 0.0
			for j := range w {
				dot += w[j] * (hi[j] - lo[j])
			}
			factor := 1 / (1 + math.Exp(math.Max(-40, math.Min(40, dot))))
			for j := range w {
				gradient[j] += factor * (hi[j] - lo[j])
			}
		}
		for j := range w {
			w[j] = math.Max(-16, math.Min(16, w[j]+.2*(gradient[j]/float64(len(pairs))-.01*w[j])))
		}
	}
	return w, nil
}

func triageNDCG(rows []triageRow, order []int) float64 {
	dcg := 0.0
	for i, index := range order[:min(len(order), 10)] {
		priority := *rows[index].sample.Example.Priority
		dcg += (math.Pow(2, float64(priority)) - 1) / math.Log2(float64(i+2))
	}
	return dcg
}

func triageRankingMetrics(ctx context.Context, rows []triageRow, weights []float64) (model.MLRankingMetrics, error) {
	m := model.MLRankingMetrics{Examples: len(rows), Groups: triageCounts(rows).Groups, BaselinePairwiseAccuracy: .5}
	scores, order, ideal, baseline := make([]float64, len(rows)), make([]int, len(rows)), make([]int, len(rows)), make([]int, len(rows))
	for i, row := range rows {
		scores[i] = triageDot(weights, row.x)
		order[i], ideal[i], baseline[i] = i, i, i
	}
	sort.SliceStable(order, func(i, j int) bool { return scores[order[i]] > scores[order[j]] })
	sort.SliceStable(ideal, func(i, j int) bool {
		return *rows[ideal[i]].sample.Example.Priority > *rows[ideal[j]].sample.Example.Priority
	})
	maximum := triageNDCG(rows, ideal)
	m.NDCG10, m.BaselineNDCG10 = triageNDCG(rows, order)/maximum, triageNDCG(rows, baseline)/maximum
	correct := 0.0
	for i := range rows {
		if err := ctx.Err(); err != nil {
			return m, err
		}
		for j := i + 1; j < len(rows); j++ {
			pi, pj := *rows[i].sample.Example.Priority, *rows[j].sample.Example.Priority
			if pi == pj {
				continue
			}
			m.ComparablePairs++
			if scores[i] == scores[j] {
				correct += .5
			} else if (scores[i] > scores[j]) == (pi > pj) {
				correct++
			}
		}
	}
	m.PairwiseAccuracy = correct / float64(m.ComparablePairs)
	return m, nil
}
