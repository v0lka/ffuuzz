package ml

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

func cloneTriageModel(t *testing.T, m *model.MLTriageModel) *model.MLTriageModel {
	t.Helper()
	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	var out model.MLTriageModel
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return &out
}

// A valid checksum must not turn malformed fitted parameters into a valid model.
func TestTriageRejectsCorruptModelStructureEvenWithFreshDigest(t *testing.T) {
	base, err := TrainTriage(context.Background(), triageTestSamples(true), DefaultTriageTrainConfig())
	if err != nil {
		t.Fatal(err)
	}
	branched := -1
	for i, tree := range base.Forest {
		if len(tree.Nodes) >= 3 {
			branched = i
			break
		}
	}
	if branched < 0 {
		t.Fatal("fixture did not learn any split")
	}
	cases := map[string]func(*model.MLTriageModel){
		"schema":          func(m *model.MLTriageModel) { m.Summary.SchemaVersion++ },
		"algorithm":       func(m *model.MLTriageModel) { m.Summary.AlgorithmVersion = "unknown" },
		"config":          func(m *model.MLTriageModel) { m.Summary.Config.Trees = 0 },
		"dimensions":      func(m *model.MLTriageModel) { m.Encoder.Dimension++ },
		"negative_scale":  func(m *model.MLTriageModel) { m.Encoder.Numeric[0].Scale = -1 },
		"infinite_scale":  func(m *model.MLTriageModel) { m.Encoder.Numeric[0].Scale = math.Inf(1) },
		"unsafe_category": func(m *model.MLTriageModel) { m.Encoder.Categorical[0].Vocabulary[0] = "PRIVATE_HOST" },
		"duplicate_category": func(m *model.MLTriageModel) {
			m.Encoder.Categorical[0].Vocabulary = append(m.Encoder.Categorical[0].Vocabulary, m.Encoder.Categorical[0].Vocabulary[0])
			m.Encoder.Dimension++
		},
		"empty_forest":          func(m *model.MLTriageModel) { m.Forest = nil },
		"empty_tree":            func(m *model.MLTriageModel) { m.Forest[branched].Nodes = nil },
		"negative_sample_count": func(m *model.MLTriageModel) { m.Forest[branched].Nodes[0].Samples = -1 },
		"negative_class_count":  func(m *model.MLTriageModel) { m.Forest[branched].Nodes[0].FalsePositive = -1 },
		"class_count_overflow":  func(m *model.MLTriageModel) { m.Forest[branched].Nodes[0].FalsePositive = 1001 },
		"cycle":                 func(m *model.MLTriageModel) { m.Forest[branched].Nodes[0].Left = 0 },
		"negative_child":        func(m *model.MLTriageModel) { m.Forest[branched].Nodes[0].Right = -1 },
		"out_of_range_child":    func(m *model.MLTriageModel) { m.Forest[branched].Nodes[0].Right = len(m.Forest[branched].Nodes) },
		"shared_child":          func(m *model.MLTriageModel) { m.Forest[branched].Nodes[0].Right = m.Forest[branched].Nodes[0].Left },
		"unreachable_node": func(m *model.MLTriageModel) {
			m.Forest[branched].Nodes = append(m.Forest[branched].Nodes, model.MLTriageTreeNode{Feature: -1, Left: -1, Right: -1, Samples: 2})
		},
		"invalid_feature":    func(m *model.MLTriageModel) { m.Forest[branched].Nodes[0].Feature = m.Encoder.Dimension },
		"infinite_threshold": func(m *model.MLTriageModel) { m.Forest[branched].Nodes[0].Threshold = math.Inf(1) },
		"nan_threshold":      func(m *model.MLTriageModel) { m.Forest[branched].Nodes[0].Threshold = math.NaN() },
		"node_count_limit": func(m *model.MLTriageModel) {
			m.Forest[branched].Nodes = make([]model.MLTriageTreeNode, 1<<(m.Summary.Config.MaxDepth+1))
		},
		"counts":                    func(m *model.MLTriageModel) { m.Summary.Samples.Train.Examples-- },
		"global_state":              func(m *model.MLTriageModel) { m.Summary.State = "insufficient_data" },
		"classifier_state":          func(m *model.MLTriageModel) { m.Summary.Classifier.State = "insufficient_data" },
		"classifier_reason":         func(m *model.MLTriageModel) { m.Summary.Classifier.ReasonCode = "TRAIN_CLASS_SUPPORT" },
		"missing_holdout_metrics":   func(m *model.MLTriageModel) { m.Summary.Classifier.Test = nil },
		"nonfinite_metrics":         func(m *model.MLTriageModel) { m.Summary.Classifier.Test.AUROC = math.Inf(1) },
		"nonfinite_precision":       func(m *model.MLTriageModel) { *m.Summary.Classifier.Test.Precision = math.NaN() },
		"nonfinite_ranking_metrics": func(m *model.MLTriageModel) { m.Summary.Ranker.Test.NDCG10 = math.NaN() },
		"ranker_state":              func(m *model.MLTriageModel) { m.Summary.Ranker.State = "insufficient_data" },
		"rank_dimensions":           func(m *model.MLTriageModel) { m.RankWeights = m.RankWeights[:1] },
		"nan_weight":                func(m *model.MLTriageModel) { m.RankWeights[0] = math.NaN() },
		"infinite_prior":            func(m *model.MLTriageModel) { m.ClassifierPrior = math.Inf(-1) },
		"not_advisory":              func(m *model.MLTriageModel) { m.Summary.Advisory = false },
		"untrusted_labels":          func(m *model.MLTriageModel) { m.Summary.LabelSource = "model" },
		"missing_limitations":       func(m *model.MLTriageModel) { m.Summary.Limitations = nil },
	}
	for name, corrupt := range cases {
		t.Run(name, func(t *testing.T) {
			m := cloneTriageModel(t, base)
			corrupt(m)
			if digest, err := triageModelDigest(m); err == nil {
				m.Summary.ModelDigest = digest
			}
			if !errors.Is(ValidateTriageModel(m), ErrTriageModel) {
				t.Fatal("corrupt model accepted")
			}
			if _, err := MarshalTriageModel(m); !errors.Is(err, ErrTriageModel) {
				t.Fatal("corrupt model marshaled", err)
			}
			if _, err := PredictTriage(context.Background(), m, triageTestFeatures(triageTestSamples(true)[0].Example)); !errors.Is(err, ErrTriageModel) {
				t.Fatal("corrupt model used for prediction", err)
			}
			if summary := TriageSummary(m); summary.State != "unavailable" || summary.ModelDigest != "" {
				t.Fatal("corrupt private summary exposed", summary)
			}
		})
	}
	if ValidateTriageModel(nil) != ErrTriageModel {
		t.Fatal("nil model accepted")
	}
}

// These structures isolate depth, reachability and DAG checks from checksums.
func TestTriageTreeRejectsDepthAndSharedDescendants(t *testing.T) {
	leaf := func(n int) model.MLTriageTreeNode {
		return model.MLTriageTreeNode{Feature: -1, Left: -1, Right: -1, Samples: n}
	}
	deep := model.MLTriageTree{Nodes: []model.MLTriageTreeNode{
		{Feature: 0, Left: 1, Right: 2, Samples: 8},
		leaf(2),
		{Feature: 0, Left: 3, Right: 4, Samples: 6},
		leaf(2),
		{Feature: 0, Left: 5, Right: 6, Samples: 4},
		leaf(2), leaf(2),
	}}
	if !validTriageTree(deep, 1, 3, 8) || validTriageTree(deep, 1, 2, 8) {
		t.Fatal("tree depth bound is incorrect")
	}
	dag := model.MLTriageTree{Nodes: []model.MLTriageTreeNode{
		{Feature: 0, Left: 1, Right: 2, Samples: 8},
		{Feature: 0, Left: 3, Right: 4, Samples: 4},
		{Feature: 0, Left: 3, Right: 5, Samples: 4},
		leaf(2), leaf(2), leaf(2),
	}}
	if validTriageTree(dag, 1, 3, 8) {
		t.Fatal("shared descendant accepted")
	}
}

func TestTriageSavedJSONRejectsTamperingAmbiguityAndResourceAbuse(t *testing.T) {
	m, err := TrainTriage(context.Background(), triageTestSamples(true), DefaultTriageTrainConfig())
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := MarshalTriageModel(m)
	if err != nil {
		t.Fatal(err)
	}
	text := string(encoded)
	cases := map[string][]byte{
		"empty":             nil,
		"null":              []byte("null"),
		"array":             []byte("[]"),
		"truncated":         encoded[:len(encoded)-1],
		"trailing_object":   append(append([]byte{}, encoded...), []byte("{}")...),
		"trailing_scalar":   append(append([]byte{}, encoded...), []byte("false")...),
		"unknown_field":     []byte(`{"PRIVATE_DATA":1,` + text[1:]),
		"duplicate_summary": []byte(`{"summary":{},` + text[1:]),
		"duplicate_nested":  []byte(strings.Replace(text, `"schema_version":1`, `"schema_version":1,"schema_version":1`, 1)),
		"duplicate_escaped": []byte(strings.Replace(text, `"schema_version":1`, `"schema_version":1,"\u0073chema_version":1`, 1)),
		"changed_checksum":  []byte(strings.Replace(text, m.Summary.ModelDigest, strings.Repeat("a", 64), 1)),
		"too_large":         []byte(strings.Repeat(" ", MaxTriageModelBytes+1)),
		"deep_json":         []byte(strings.Repeat("[", 40) + "0" + strings.Repeat("]", 40)),
		"many_tokens":       []byte("[" + strings.Repeat("0,", 200001) + "0]"),
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			if restored, err := UnmarshalTriageModel(data); !errors.Is(err, ErrTriageModel) || restored != nil || strings.Contains(err.Error(), "PRIVATE") {
				t.Fatal("ambiguous or corrupted model accepted", err)
			}
		})
	}
	if _, err := UnmarshalTriageModel(append([]byte("\n "), append(encoded, '\n')...)); err != nil {
		t.Fatal("legal JSON whitespace rejected", err)
	}
}
