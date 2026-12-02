package ml

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"math"
	"reflect"
	"sort"

	"ffuuzz/internal/model"
)

func triageFinite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }
func triageUnit(v float64) bool   { return triageFinite(v) && v >= -1e-12 && v <= 1+1e-12 }

func validTriageCounts(c model.MLTriageSplitCounts) bool {
	if c.Examples < 0 || c.Examples > MaxTriageExamples || c.Groups < 0 || c.Groups > c.Examples || c.TruePositive < 0 || c.TruePositive > c.Examples || c.FalsePositive < 0 || c.FalsePositive > c.Examples || c.TruePositive+c.FalsePositive != c.Examples {
		return false
	}
	if c.TruePositiveGroups < 0 || c.TruePositiveGroups > min(c.Groups, c.TruePositive) || c.FalsePositiveGroups < 0 || c.FalsePositiveGroups > min(c.Groups, c.FalsePositive) || c.TruePositiveGroups+c.FalsePositiveGroups < c.Groups {
		return false
	}
	if (c.TruePositive > 0) != (c.TruePositiveGroups > 0) || (c.FalsePositive > 0) != (c.FalsePositiveGroups > 0) || (c.Examples > 0) != (c.Groups > 0) {
		return false
	}
	return c.PriorityExamples >= 0 && c.PriorityExamples <= c.Examples && c.PriorityGroups >= 0 && c.PriorityGroups <= min(c.Groups, c.PriorityExamples) && c.PriorityLevels >= 0 && c.PriorityLevels <= min(c.PriorityExamples, 4) && (c.PriorityExamples > 0) == (c.PriorityGroups > 0) && (c.PriorityExamples > 0) == (c.PriorityLevels > 0)
}

func triageCountsClassifierReason(c model.MLTriageDatasetCounts) string {
	for i, x := range []model.MLTriageSplitCounts{c.Train, c.Validation, c.Test} {
		n, perClass, groups, classGroups := 12, 4, 4, 2
		if i == 0 {
			n, perClass, groups, classGroups = 32, 8, 8, 4
		}
		if x.Examples < n || x.TruePositive < perClass || x.FalsePositive < perClass || x.Groups < groups || x.TruePositiveGroups < classGroups || x.FalsePositiveGroups < classGroups {
			return []string{"TRAIN_CLASS_SUPPORT", "VALIDATION_CLASS_SUPPORT", "TEST_CLASS_SUPPORT"}[i]
		}
	}
	return ""
}

func triageCountsRankerReason(c model.MLTriageDatasetCounts) string {
	for i, x := range []model.MLTriageSplitCounts{c.Train, c.Validation, c.Test} {
		n, groups := 12, 4
		if i == 0 {
			n, groups = 32, 8
		}
		if x.PriorityExamples < n || x.PriorityGroups < groups || x.PriorityLevels < 2 {
			return []string{"TRAIN_PRIORITY_SUPPORT", "VALIDATION_PRIORITY_SUPPORT", "TEST_PRIORITY_SUPPORT"}[i]
		}
	}
	return ""
}

func validTriageClassification(m *model.MLClassificationMetrics, c model.MLTriageSplitCounts) bool {
	if m == nil || m.Examples != c.Examples || m.Groups != c.Groups || m.TruePositive < 0 || m.TruePositive > c.Examples || m.FalsePositive < 0 || m.FalsePositive > c.Examples || m.TrueNegative < 0 || m.TrueNegative > c.Examples || m.FalseNegative < 0 || m.FalseNegative > c.Examples || m.TruePositive+m.FalseNegative != c.FalsePositive || m.TrueNegative+m.FalsePositive != c.TruePositive {
		return false
	}
	for _, x := range []float64{m.Accuracy, m.BalancedAccuracy, m.Recall, m.F1, m.AUROC, m.AveragePrecision, m.Brier} {
		if !triageUnit(x) {
			return false
		}
	}
	if m.TruePositive+m.FalsePositive == 0 {
		return m.Precision == nil
	}
	return m.Precision != nil && triageUnit(*m.Precision)
}

func validTriageRanking(m *model.MLRankingMetrics, c model.MLTriageSplitCounts) bool {
	return m != nil && m.Examples == c.PriorityExamples && m.Groups == c.PriorityGroups && m.ComparablePairs > 0 && m.ComparablePairs <= c.PriorityExamples*(c.PriorityExamples-1)/2 && triageUnit(m.NDCG10) && triageUnit(m.PairwiseAccuracy) && triageUnit(m.BaselineNDCG10) && m.BaselinePairwiseAccuracy == .5
}

// Structural checks precede serialization so hostile in-memory slices are bounded.
func validateTriageStructure(m *model.MLTriageModel) error {
	if m == nil {
		return ErrTriageModel
	}
	s := m.Summary
	config, err := ResolveTriageTrainConfig(s.Config)
	spec, supported := triageSchema(s.FeatureSchemaVersion)
	if err != nil || config != s.Config || s.SchemaVersion != 1 || !supported || s.AlgorithmVersion != spec.algorithm || !s.Advisory || s.LabelSource != "human_review" || !triageDigest(s.DatasetSHA256) || !triageDigest(s.ModelDigest) || !reflect.DeepEqual(s.Limitations, triageLimitations()) {
		return ErrTriageModel
	}
	c := s.Samples
	if c.InputExamples < 0 || c.InputExamples > MaxTriageExamples || c.DuplicatesRemoved < 0 || c.DuplicatesRemoved > c.InputExamples || c.Train.Examples+c.Validation.Examples+c.Test.Examples != c.InputExamples-c.DuplicatesRemoved || !validTriageCounts(c.Train) || !validTriageCounts(c.Validation) || !validTriageCounts(c.Test) {
		return ErrTriageModel
	}
	if s.FeatureSchemaVersion == 1 {
		if s.FeatureCoverage != nil {
			return ErrTriageModel
		}
	} else if !validTriageFeatureCoverage(s.FeatureCoverage, c) {
		return ErrTriageModel
	}
	e := m.Encoder
	if e.Version != spec.encoder || e.Dimension < 1 || e.Dimension > MaxTriageFeatures || len(e.Numeric) != len(spec.numeric) || len(e.Categorical) != len(spec.categorical) {
		return ErrTriageModel
	}
	dimension := 2 * len(e.Numeric)
	for i, n := range e.Numeric {
		if n.Name != spec.numeric[i] || !triageFinite(n.Mean) || math.Abs(n.Mean) > 32 || !triageFinite(n.Scale) || n.Scale < 1e-12 || n.Scale > 64 {
			return ErrTriageModel
		}
	}
	for i, category := range e.Categorical {
		if category.Name != spec.categorical[i] || len(category.Vocabulary) > 32 || !sort.StringsAreSorted(category.Vocabulary) {
			return ErrTriageModel
		}
		for j, v := range category.Vocabulary {
			if !safeTriageCategory(category.Name, v) || j > 0 && v == category.Vocabulary[j-1] {
				return ErrTriageModel
			}
		}
		dimension += len(category.Vocabulary) + 2
	}
	if dimension != e.Dimension {
		return ErrTriageModel
	}
	prior := 0.0
	if c.Train.Examples > 0 {
		prior = float64(c.Train.FalsePositive) / float64(c.Train.Examples)
	}
	if m.ClassifierPrior != prior {
		return ErrTriageModel
	}
	classifier := s.Classifier
	if classifier.AlgorithmVersion != spec.classifier || classifier.TrainSamples != c.Train.Examples {
		return ErrTriageModel
	}
	if reason := triageCountsClassifierReason(c); reason != "" {
		if classifier.State != "insufficient_data" || classifier.ReasonCode != reason || len(m.Forest) != 0 || classifier.Validation != nil || classifier.Test != nil || classifier.ValidationBaseline != nil || classifier.TestBaseline != nil {
			return ErrTriageModel
		}
	} else {
		if classifier.State != "ready" || classifier.ReasonCode != "" || len(m.Forest) != config.Trees || !validTriageClassification(classifier.Validation, c.Validation) || !validTriageClassification(classifier.Test, c.Test) || !validTriageClassification(classifier.ValidationBaseline, c.Validation) || !validTriageClassification(classifier.TestBaseline, c.Test) {
			return ErrTriageModel
		}
		for _, tree := range m.Forest {
			if !validTriageTree(tree, e.Dimension, config.MaxDepth, min(c.Train.Examples, 512)) {
				return ErrTriageModel
			}
		}
	}
	ranker := s.Ranker
	if ranker.AlgorithmVersion != spec.ranker || ranker.TrainSamples != c.Train.PriorityExamples {
		return ErrTriageModel
	}
	if reason := triageCountsRankerReason(c); reason != "" {
		if ranker.State != "insufficient_data" || ranker.ReasonCode != reason || ranker.TrainPairs != 0 || len(m.RankWeights) != 0 || ranker.Validation != nil || ranker.Test != nil {
			return ErrTriageModel
		}
	} else if ranker.State == "insufficient_data" {
		if ranker.ReasonCode != "TRAIN_PRIORITY_PAIRS" || ranker.TrainPairs < 1 || ranker.TrainPairs >= 32 || len(m.RankWeights) != 0 || ranker.Validation != nil || ranker.Test != nil {
			return ErrTriageModel
		}
	} else {
		if ranker.State != "ready" || ranker.ReasonCode != "" || ranker.TrainPairs < 32 || ranker.TrainPairs > MaxTriagePairs || len(m.RankWeights) != e.Dimension || !validTriageRanking(ranker.Validation, c.Validation) || !validTriageRanking(ranker.Test, c.Test) {
			return ErrTriageModel
		}
		for _, v := range m.RankWeights {
			if !triageFinite(v) || math.Abs(v) > 16 {
				return ErrTriageModel
			}
		}
	}
	state := "insufficient_data"
	if classifier.State == "ready" || ranker.State == "ready" {
		state = "ready"
	}
	if s.State != state {
		return ErrTriageModel
	}
	return nil
}

// Parent totals, unique reachability and depth bounds reject cycles and DAG aliases.
func validTriageTree(tree model.MLTriageTree, dimension, depth, rootSamples int) bool {
	if len(tree.Nodes) < 1 || len(tree.Nodes) > (1<<(depth+1))-1 || tree.Nodes[0].Samples != rootSamples {
		return false
	}
	seen := make([]bool, len(tree.Nodes))
	var visit func(int, int) bool
	visit = func(index, level int) bool {
		if index < 0 || index >= len(tree.Nodes) || level > depth || seen[index] {
			return false
		}
		seen[index] = true
		n := tree.Nodes[index]
		if n.Samples < 2 || n.Samples > rootSamples || n.FalsePositive < 0 || n.FalsePositive > n.Samples || !triageFinite(n.Threshold) {
			return false
		}
		if n.Feature == -1 {
			return n.Left == -1 && n.Right == -1 && n.Threshold == 0
		}
		if n.Feature < 0 || n.Feature >= dimension || n.Threshold < -8 || n.Threshold > 8 || n.Left <= index || n.Right <= index || n.Left == n.Right || n.Left >= len(tree.Nodes) || n.Right >= len(tree.Nodes) {
			return false
		}
		l, r := tree.Nodes[n.Left], tree.Nodes[n.Right]
		return l.Samples+r.Samples == n.Samples && l.FalsePositive+r.FalsePositive == n.FalsePositive && visit(n.Left, level+1) && visit(n.Right, level+1)
	}
	if !visit(0, 0) {
		return false
	}
	for _, v := range seen {
		if !v {
			return false
		}
	}
	return true
}

func triageModelDigest(m *model.MLTriageModel) (string, error) {
	copyModel := *m
	copyModel.Summary.ModelDigest = ""
	data, err := json.Marshal(copyModel)
	if err != nil || len(data) > MaxTriageModelBytes {
		return "", ErrTriageModel
	}
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:]), nil
}

func ValidateTriageModel(m *model.MLTriageModel) error {
	if err := validateTriageStructure(m); err != nil {
		return err
	}
	digest, err := triageModelDigest(m)
	if err != nil || digest != m.Summary.ModelDigest {
		return ErrTriageModel
	}
	return nil
}

func MarshalTriageModel(m *model.MLTriageModel) ([]byte, error) {
	if err := ValidateTriageModel(m); err != nil {
		return nil, err
	}
	data, err := json.Marshal(m)
	if err != nil || len(data) > MaxTriageModelBytes {
		return nil, ErrTriageModel
	}
	return data, nil
}

// Duplicate fields are rejected before typed decoding can silently overwrite them.
func triageStrictJSON(data []byte) bool {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	tokens := 0
	var value func(int) bool
	value = func(depth int) bool {
		tokens++
		if depth > 32 || tokens > 200000 {
			return false
		}
		t, err := decoder.Token()
		if err != nil {
			return false
		}
		delim, ok := t.(json.Delim)
		if !ok {
			return true
		}
		switch delim {
		case '{':
			keys := map[string]bool{}
			for decoder.More() {
				key, err := decoder.Token()
				if err != nil {
					return false
				}
				s, ok := key.(string)
				if !ok || keys[s] {
					return false
				}
				keys[s] = true
				if !value(depth + 1) {
					return false
				}
			}
		case '[':
			for decoder.More() {
				if !value(depth + 1) {
					return false
				}
			}
		default:
			return false
		}
		end, err := decoder.Token()
		if err != nil {
			return false
		}
		return delim == '{' && end == json.Delim('}') || delim == '[' && end == json.Delim(']')
	}
	if !value(0) {
		return false
	}
	_, err := decoder.Token()
	return err == io.EOF
}

func UnmarshalTriageModel(data []byte) (*model.MLTriageModel, error) {
	if len(data) < 1 || len(data) > MaxTriageModelBytes || !triageStrictJSON(data) {
		return nil, ErrTriageModel
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var m model.MLTriageModel
	if err := decoder.Decode(&m); err != nil {
		return nil, ErrTriageModel
	}
	if err := ValidateTriageModel(&m); err != nil {
		return nil, err
	}
	return &m, nil
}
