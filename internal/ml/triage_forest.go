package ml

import (
	"context"
	"math"
	"math/rand"
	"sort"

	"ffuuzz/internal/model"
)

// Admission counts independent endpoint groups as well as examples per class.
func triageClassifierSupport(rows []triageRow, training bool) bool {
	minimum, perClass, groups, classGroups := 12, 4, 4, 2
	if training {
		minimum, perClass, groups, classGroups = 32, 8, 8, 4
	}
	counts := triageCounts(rows)
	fpGroups, tpGroups := map[string]bool{}, map[string]bool{}
	for _, row := range rows {
		if row.sample.Example.Label == "false_positive" {
			fpGroups[row.sample.Example.GroupSHA256] = true
		} else {
			tpGroups[row.sample.Example.GroupSHA256] = true
		}
	}
	return counts.Examples >= minimum && counts.FalsePositive >= perClass && counts.TruePositive >= perClass && counts.Groups >= groups && len(fpGroups) >= classGroups && len(tpGroups) >= classGroups
}

func triageClassifierReason(train, validation, test []triageRow) string {
	for i, rows := range [][]triageRow{train, validation, test} {
		if !triageClassifierSupport(rows, i == 0) {
			return []string{"TRAIN_CLASS_SUPPORT", "VALIDATION_CLASS_SUPPORT", "TEST_CLASS_SUPPORT"}[i]
		}
	}
	return ""
}

func triageFP(row triageRow) int {
	if row.sample.Example.Label == "false_positive" {
		return 1
	}
	return 0
}

func triageGini(fp, n int) float64 {
	if n == 0 {
		return 0
	}
	p := float64(fp) / float64(n)
	return 2 * p * (1 - p)
}

// Each tree bootstraps train rows; split search samples features at every node.
func fitTriageForest(ctx context.Context, rows []triageRow, cfg model.MLTriageTrainConfig) ([]model.MLTriageTree, error) {
	rng := rand.New(rand.NewSource(cfg.Seed))
	forest := make([]model.MLTriageTree, 0, cfg.Trees)
	for range cfg.Trees {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		indices := make([]int, min(len(rows), 512))
		for i := range indices {
			indices[i] = rng.Intn(len(rows))
		}
		tree := model.MLTriageTree{Nodes: []model.MLTriageTreeNode{}}
		if _, err := growTriageTree(ctx, &tree, rows, indices, cfg.MaxDepth, rng); err != nil {
			return nil, err
		}
		forest = append(forest, tree)
	}
	return forest, nil
}

func growTriageTree(ctx context.Context, tree *model.MLTriageTree, rows []triageRow, indices []int, depth int, rng *rand.Rand) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	fp := 0
	for _, index := range indices {
		fp += triageFP(rows[index])
	}
	nodeIndex := len(tree.Nodes)
	tree.Nodes = append(tree.Nodes, model.MLTriageTreeNode{Feature: -1, Left: -1, Right: -1, Samples: len(indices), FalsePositive: fp})
	if depth == 0 || len(indices) < 4 || fp == 0 || fp == len(indices) {
		return nodeIndex, nil
	}
	dimension := len(rows[0].x)
	features := rng.Perm(dimension)[:max(1, int(math.Sqrt(float64(dimension))))]
	bestGain, bestFeature, bestThreshold := 1e-12, -1, 0.0
	parentGini := triageGini(fp, len(indices))
	for _, feature := range features {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		values := make([]float64, len(indices))
		for i, index := range indices {
			values[i] = rows[index].x[feature]
		}
		sort.Float64s(values)
		// Quantile candidates cap CPU even when every observation is distinct.
		for q := 1; q <= 16; q++ {
			k := max(1, min(len(values)-1, q*len(values)/17))
			if values[k-1] >= values[k] {
				continue
			}
			threshold := values[k-1] + (values[k]-values[k-1])/2
			leftN, leftFP := 0, 0
			for _, index := range indices {
				if rows[index].x[feature] < threshold {
					leftN++
					leftFP += triageFP(rows[index])
				}
			}
			rightN := len(indices) - leftN
			if leftN < 2 || rightN < 2 {
				continue
			}
			gain := parentGini - (float64(leftN)*triageGini(leftFP, leftN)+float64(rightN)*triageGini(fp-leftFP, rightN))/float64(len(indices))
			if gain > bestGain+1e-12 || bestFeature >= 0 && math.Abs(gain-bestGain) <= 1e-12 && (feature < bestFeature || feature == bestFeature && threshold < bestThreshold) {
				bestGain, bestFeature, bestThreshold = gain, feature, threshold
			}
		}
	}
	if bestFeature < 0 {
		return nodeIndex, nil
	}
	left, right := []int{}, []int{}
	for _, index := range indices {
		if rows[index].x[bestFeature] < bestThreshold {
			left = append(left, index)
		} else {
			right = append(right, index)
		}
	}
	l, err := growTriageTree(ctx, tree, rows, left, depth-1, rng)
	if err != nil {
		return 0, err
	}
	r, err := growTriageTree(ctx, tree, rows, right, depth-1, rng)
	if err != nil {
		return 0, err
	}
	tree.Nodes[nodeIndex].Feature, tree.Nodes[nodeIndex].Threshold = bestFeature, bestThreshold
	tree.Nodes[nodeIndex].Left, tree.Nodes[nodeIndex].Right = l, r
	return nodeIndex, nil
}

// Averaged leaf frequencies are uncalibrated review-label scores, not risk.
func predictTriageForest(forest []model.MLTriageTree, x []float64) float64 {
	total := 0.0
	for _, tree := range forest {
		n := tree.Nodes[0]
		for n.Feature >= 0 {
			if x[n.Feature] < n.Threshold {
				n = tree.Nodes[n.Left]
			} else {
				n = tree.Nodes[n.Right]
			}
		}
		total += float64(n.FalsePositive) / float64(n.Samples)
	}
	return total / float64(len(forest))
}

// Tied score blocks give the same ROC/AP result regardless of finding ordering.
func triageClassificationMetrics(rows []triageRow, scores []float64) model.MLClassificationMetrics {
	m := model.MLClassificationMetrics{Examples: len(rows), Groups: triageCounts(rows).Groups}
	positive, negative := 0, 0
	for i, row := range rows {
		y, p := triageFP(row), scores[i]
		positive += y
		negative += 1 - y
		m.Brier += (p - float64(y)) * (p - float64(y))
		switch {
		case p >= .5 && y == 1:
			m.TruePositive++
		case p >= .5 && y == 0:
			m.FalsePositive++
		case p < .5 && y == 0:
			m.TrueNegative++
		default:
			m.FalseNegative++
		}
	}
	m.Accuracy = float64(m.TruePositive+m.TrueNegative) / float64(len(rows))
	m.Recall = float64(m.TruePositive) / float64(positive)
	m.BalancedAccuracy = .5 * (m.Recall + float64(m.TrueNegative)/float64(negative))
	if m.TruePositive+m.FalsePositive > 0 {
		p := float64(m.TruePositive) / float64(m.TruePositive+m.FalsePositive)
		m.Precision = &p
	}
	if n := 2*m.TruePositive + m.FalsePositive + m.FalseNegative; n > 0 {
		m.F1 = float64(2*m.TruePositive) / float64(n)
	}
	m.Brier /= float64(len(rows))
	order := make([]int, len(rows))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool { return scores[order[i]] > scores[order[j]] })
	tp, fp := 0, 0
	for i := 0; i < len(order); {
		j, groupTP := i, 0
		for j < len(order) && scores[order[j]] == scores[order[i]] {
			groupTP += triageFP(rows[order[j]])
			j++
		}
		groupFP := j - i - groupTP
		// Area uses trapezoids; AP uses precision at each distinct threshold.
		m.AUROC += float64(groupFP) * float64(2*tp+groupTP) / 2 / float64(positive*negative)
		tp += groupTP
		fp += groupFP
		m.AveragePrecision += float64(groupTP) / float64(positive) * float64(tp) / float64(tp+fp)
		i = j
	}
	return m
}
