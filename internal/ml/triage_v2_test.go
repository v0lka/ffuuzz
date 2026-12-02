package ml

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

func triageV2Sample(s model.MLTriageSample) model.MLTriageSample {
	s = cloneTriageSamples([]model.MLTriageSample{s})[0]
	e := &s.Example
	e.FeatureSchemaVersion = 2
	e.InputSHA256 = triageTestDigest("v2/" + e.InputSHA256)
	e.Features["endpoint_pattern"], e.Features["mutation_type"] = "literal", "json"
	coefficient := -.8
	if e.Label == "false_positive" {
		coefficient = .8
	}
	e.Features["baseline_latency_correlation"], e.Features["baseline_body_correlation"] = coefficient, coefficient
	e.Features["baseline_latency_pairs"], e.Features["baseline_body_pairs"] = 3, 3
	matched := 1
	if e.Priority != nil {
		matched = *e.Priority
	}
	e.Features["reproduction_completed_runs"], e.Features["reproduction_matched_runs"], e.Features["reproducibility_rate"] = 4, matched, float64(matched)/4
	return s
}

func triageV2Samples() []model.MLTriageSample {
	rows := triageTestSamples(true)
	for i := range rows {
		rows[i] = triageV2Sample(rows[i])
	}
	return rows
}

func removeTriageFeature(e *model.DatasetExample, name string) {
	delete(e.Features, name)
	e.Missing = append(e.Missing, name)
}

// The new observations must carry learnable signal without old numeric proxies.
func TestTriageV2LearnsNewHumanTargetsWithoutLegacyFeatureSignal(t *testing.T) {
	rows := triageV2Samples()
	for i := range rows {
		for _, name := range triageNumericNames {
			delete(rows[i].Example.Features, name)
		}
	}
	m, err := TrainTriage(context.Background(), rows, DefaultTriageTrainConfig())
	if err != nil {
		t.Fatal(err)
	}
	if m.Summary.FeatureSchemaVersion != 2 || m.Summary.AlgorithmVersion != "triage-rf-pairwise-v2" || m.Encoder.Version != "triage-tabular-v2" || m.Summary.Classifier.State != "ready" || m.Summary.Ranker.State != "ready" || m.Summary.Classifier.Test.BalancedAccuracy < .8 || m.Summary.Ranker.Test.PairwiseAccuracy < .8 {
		t.Fatal("new measured signal was not learned", m.Summary)
	}
	for _, split := range []model.MLTriageSplitFeatureCoverage{m.Summary.FeatureCoverage.Train, m.Summary.FeatureCoverage.Validation, m.Summary.FeatureCoverage.Test} {
		if split.LegacyExamples != 0 || split.CurrentExamples == 0 {
			t.Fatal("native examples marked as legacy", split)
		}
		for _, count := range split.Present {
			if count != split.CurrentExamples {
				t.Fatal("measured feature omitted from coverage", split)
			}
		}
	}
	data, err := MarshalTriageModel(m)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := UnmarshalTriageModel(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows[:4] {
		p, err := PredictTriage(context.Background(), restored, triageTestFeatures(row.Example))
		if err != nil || p.FeatureSchemaVersion != 2 || p.Classifier.PredictedLabel != row.Example.Label || p.Classifier.FalsePositiveScore == nil || p.Ranker.PriorityScore == nil {
			t.Fatal("v2 restored prediction failed", p, err)
		}
	}
	if _, err := PredictTriage(context.Background(), m, triageTestFeatures(triageTestSamples(true)[0].Example)); !errors.Is(err, ErrTriageFeatures) {
		t.Fatal("v2 model silently reinterpreted v1 inference input", err)
	}
}

func TestTriageV2MixedFitPreservesFrozenSourcesAndMissingObservations(t *testing.T) {
	rows := triageTestSamples(true)
	for i := range rows {
		if i%2 == 0 {
			rows[i] = triageV2Sample(rows[i])
		}
	}
	before, _ := json.Marshal(rows)
	m, err := TrainTriage(context.Background(), rows, DefaultTriageTrainConfig())
	if err != nil {
		t.Fatal(err)
	}
	after, _ := json.Marshal(rows)
	if string(before) != string(after) {
		t.Fatal("training rewrote immutable source snapshots")
	}
	coverage := m.Summary.FeatureCoverage
	for i, c := range []model.MLTriageSplitFeatureCoverage{coverage.Train, coverage.Validation, coverage.Test} {
		want := []int{20, 6, 6}[i]
		if c.LegacyExamples != want || c.CurrentExamples != want {
			t.Fatal("mixed source counts are incorrect", c)
		}
		for _, name := range triageNewFeatureNames {
			if c.Present[name] != want {
				t.Fatal("legacy rows counted as measured", name, c)
			}
		}
	}
	for _, numeric := range m.Encoder.Numeric {
		if numeric.Name == "baseline_latency_correlation" && math.Abs(numeric.Mean-signedTriageLog(-.8)) > 1e-12 {
			t.Fatal("missing legacy coefficient entered fitted mean as zero", numeric)
		}
	}
	digest, err := TriageDatasetDigest(context.Background(), cloneTriageSamples(rows))
	if err != nil || digest != m.Summary.DatasetSHA256 {
		t.Fatal("mixed snapshot roundtrip changed original source schemas", err)
	}
	public := TriageSummary(m)
	public.FeatureCoverage.Train.Present["endpoint_pattern"] = 0
	if m.Summary.FeatureCoverage.Train.Present["endpoint_pattern"] != 20 || ValidateTriageModel(m) != nil {
		t.Fatal("public coverage aliases private fit")
	}
	empty, err := TrainTriage(context.Background(), nil, DefaultTriageTrainConfig())
	if err != nil || empty.Summary.FeatureSchemaVersion != 2 || empty.Summary.FeatureCoverage == nil || empty.Summary.State != "insufficient_data" {
		t.Fatal("empty training did not default to explicit v2", err)
	}
}

func TestTriageV2CoverageReportsMissingAndDeduplicatedMeasurements(t *testing.T) {
	rows := triageV2Samples()
	for _, name := range []string{"baseline_latency_correlation", "baseline_latency_pairs", "baseline_body_correlation", "baseline_body_pairs", "reproduction_completed_runs", "reproduction_matched_runs", "reproducibility_rate"} {
		removeTriageFeature(&rows[0].Example, name)
	}
	m, err := TrainTriage(context.Background(), rows, DefaultTriageTrainConfig())
	if err != nil {
		t.Fatal(err)
	}
	c := m.Summary.FeatureCoverage.Train
	if c.CurrentExamples != 40 || c.Present["baseline_latency_pairs"] != 39 || c.Present["reproducibility_rate"] != 39 || c.Present["endpoint_pattern"] != 40 {
		t.Fatal("unknown counts became measured zeros", c)
	}
	rows = triageV2Samples()
	duplicate := cloneTriageSamples(rows[:1])[0]
	duplicate.Example.FindingID = rows[1].Example.FindingID
	duplicate.ReviewID = rows[1].ReviewID
	rows[1] = duplicate
	m, err = TrainTriage(context.Background(), rows, DefaultTriageTrainConfig())
	if err != nil {
		t.Fatal(err)
	}
	if m.Summary.Samples.DuplicatesRemoved != 1 || m.Summary.FeatureCoverage.Train.CurrentExamples != 39 || m.Summary.FeatureCoverage.Train.Present["endpoint_pattern"] != 39 {
		t.Fatal("coverage was counted before exact-input dedup", m.Summary.FeatureCoverage)
	}
}

func TestTriageV2FittingExcludesNewHoldoutObservations(t *testing.T) {
	a := triageV2Samples()
	b := cloneTriageSamples(a)
	for i := range b {
		if b[i].Example.Split == "train" {
			continue
		}
		b[i].Example.Features["baseline_latency_correlation"] = -.123
		b[i].Example.Features["baseline_body_correlation"] = .321
		b[i].Example.Features["mutation_type"] = "grammar"
		b[i].Example.Features["endpoint_pattern"] = "auth"
		b[i].Example.Features["reproduction_matched_runs"] = 4
		b[i].Example.Features["reproducibility_rate"] = 1
	}
	m1, err := TrainTriage(context.Background(), a, DefaultTriageTrainConfig())
	if err != nil {
		t.Fatal(err)
	}
	m2, err := TrainTriage(context.Background(), b, DefaultTriageTrainConfig())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(m1.Encoder, m2.Encoder) || !reflect.DeepEqual(m1.Forest, m2.Forest) || !reflect.DeepEqual(m1.RankWeights, m2.RankWeights) || m1.Summary.DatasetSHA256 == m2.Summary.DatasetSHA256 {
		t.Fatal("new holdout values contaminated fitted parameters")
	}
}

func TestTriageV2RejectsInvalidNativeFeatures(t *testing.T) {
	cases := map[string]func(*model.DatasetExample){
		"raw_endpoint":                   func(e *model.DatasetExample) { e.Features["endpoint_pattern"] = "https://PRIVATE_HOST/admin/SECRET" },
		"raw_mutation":                   func(e *model.DatasetExample) { e.Features["mutation_type"] = "json:PRIVATE_PAYLOAD" },
		"unknown_endpoint":               func(e *model.DatasetExample) { e.Features["endpoint_pattern"] = "unknown" },
		"correlation_below_minus_one":    func(e *model.DatasetExample) { e.Features["baseline_latency_correlation"] = -1.01 },
		"correlation_above_one":          func(e *model.DatasetExample) { e.Features["baseline_body_correlation"] = 1.01 },
		"nonfinite_coefficient":          func(e *model.DatasetExample) { e.Features["baseline_body_correlation"] = math.NaN() },
		"pairs_fraction":                 func(e *model.DatasetExample) { e.Features["baseline_latency_pairs"] = 3.1 },
		"pairs_negative":                 func(e *model.DatasetExample) { e.Features["baseline_body_pairs"] = -1 },
		"pairs_too_many":                 func(e *model.DatasetExample) { e.Features["baseline_body_pairs"] = 21 },
		"pairs_too_few_for_coefficient":  func(e *model.DatasetExample) { e.Features["baseline_latency_pairs"] = 2 },
		"unknown_pairs_with_coefficient": func(e *model.DatasetExample) { removeTriageFeature(e, "baseline_latency_pairs") },
		"missing_not_explicit":           func(e *model.DatasetExample) { delete(e.Features, "endpoint_pattern") },
		"reproduction_fraction":          func(e *model.DatasetExample) { e.Features["reproduction_completed_runs"] = 3.1 },
		"reproduction_too_few":           func(e *model.DatasetExample) { e.Features["reproduction_completed_runs"] = 2 },
		"reproduction_too_many":          func(e *model.DatasetExample) { e.Features["reproduction_completed_runs"] = 21 },
		"negative_matched":               func(e *model.DatasetExample) { e.Features["reproduction_matched_runs"] = -1 },
		"matched_over_completed":         func(e *model.DatasetExample) { e.Features["reproduction_matched_runs"] = 5 },
		"inconsistent_rate":              func(e *model.DatasetExample) { e.Features["reproducibility_rate"] = .75 },
		"rate_out_of_range":              func(e *model.DatasetExample) { e.Features["reproducibility_rate"] = 1.01 },
		"partial_reproduction":           func(e *model.DatasetExample) { removeTriageFeature(e, "reproduction_completed_runs") },
		"legacy_with_v2_values":          func(e *model.DatasetExample) { e.FeatureSchemaVersion = 1 },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			rows := triageV2Samples()
			mutate(&rows[0].Example)
			if _, err := TriageDatasetDigest(context.Background(), rows); err == nil || strings.Contains(err.Error(), "PRIVATE") {
				t.Fatal("invalid measured feature admitted", err)
			}
		})
	}
	rows := triageV2Samples()
	rows[0].Example.Features["baseline_body_correlation"] = 0
	rows[0].Example.Features["baseline_latency_correlation"] = -1
	rows[0].Example.Features["reproduction_completed_runs"] = 3
	rows[0].Example.Features["reproduction_matched_runs"] = 0
	rows[0].Example.Features["reproducibility_rate"] = 0
	if _, err := TriageDatasetDigest(context.Background(), rows); err != nil {
		t.Fatal("measured zero or negative correlation rejected", err)
	}
}

func TestTriageV2RejectsCoverageAndVersionContradictions(t *testing.T) {
	m, err := TrainTriage(context.Background(), triageV2Samples(), DefaultTriageTrainConfig())
	if err != nil {
		t.Fatal(err)
	}
	for name, corrupt := range map[string]func(*model.MLTriageModel){
		"nil_coverage":                       func(m *model.MLTriageModel) { m.Summary.FeatureCoverage = nil },
		"negative_coverage":                  func(m *model.MLTriageModel) { m.Summary.FeatureCoverage.Train.LegacyExamples = -1 },
		"contradictory_coverage":             func(m *model.MLTriageModel) { m.Summary.FeatureCoverage.Train.CurrentExamples-- },
		"impossible_coverage":                func(m *model.MLTriageModel) { m.Summary.FeatureCoverage.Train.Present["endpoint_pattern"] = 41 },
		"unknown_coverage_key":               func(m *model.MLTriageModel) { m.Summary.FeatureCoverage.Train.Present["PRIVATE"] = 0 },
		"missing_coverage_key":               func(m *model.MLTriageModel) { delete(m.Summary.FeatureCoverage.Train.Present, "mutation_type") },
		"partial_reproduction_coverage":      func(m *model.MLTriageModel) { m.Summary.FeatureCoverage.Train.Present["reproducibility_rate"]-- },
		"correlation_without_pairs_coverage": func(m *model.MLTriageModel) { m.Summary.FeatureCoverage.Train.Present["baseline_body_pairs"]-- },
		"legacy_algorithm":                   func(m *model.MLTriageModel) { m.Summary.AlgorithmVersion = "triage-rf-pairwise-v1" },
		"legacy_encoder":                     func(m *model.MLTriageModel) { m.Encoder.Version = "triage-tabular-v1" },
		"legacy_classifier":                  func(m *model.MLTriageModel) { m.Summary.Classifier.AlgorithmVersion = "human-fp-random-forest-v1" },
		"legacy_ranker":                      func(m *model.MLTriageModel) { m.Summary.Ranker.AlgorithmVersion = "human-priority-pairwise-v1" },
		"downgrade":                          func(m *model.MLTriageModel) { m.Summary.FeatureSchemaVersion = 1 },
	} {
		t.Run(name, func(t *testing.T) {
			changed := cloneTriageModel(t, m)
			corrupt(changed)
			changed.Summary.ModelDigest, _ = triageModelDigest(changed)
			if ValidateTriageModel(changed) != ErrTriageModel {
				t.Fatal("inconsistent metadata accepted")
			}
		})
	}
	legacy, err := UnmarshalTriageModel(triageLegacyFixture(t, triageFrozenLegacyModel))
	if err != nil {
		t.Fatal(err)
	}
	legacy.Summary.FeatureCoverage = m.Summary.FeatureCoverage
	legacy.Summary.ModelDigest, _ = triageModelDigest(legacy)
	if ValidateTriageModel(legacy) != ErrTriageModel {
		t.Fatal("coverage silently changed legacy schema semantics")
	}
}

func TestTriageV2MaximumDatasetAndFiniteVocabularyStayBounded(t *testing.T) {
	rows := triageMaximumSamples()
	findingTypes := []model.FindingType{model.FindingTimeout, model.FindingServerError, model.FindingLatencyRegression,
		model.FindingRegexMatch, model.FindingStatusCodeChange, model.FindingResponseSize, model.FindingHeaderChange,
		model.FindingResponseDiff, model.FindingConnectionError, model.FindingOpenRedirect, model.FindingReflection,
		model.FindingIsolationForest, model.FindingEmbedding}
	methods := []string{"GET", "HEAD", "POST", "PUT", "DELETE", "CONNECT", "OPTIONS", "TRACE", "PATCH", "OTHER"}
	patterns := []string{"root", "literal", "parameterized", "static", "auth"}
	mutations := []string{"uri", "header", "json", "param", "xml", "multipart", "auth", "cors", "encoding", "graphql", "grammar", "primitive", "sequence", "combined", "other"}
	for i := range rows {
		rows[i] = triageV2Sample(rows[i])
		v := rows[i].Example.Features
		v["finding_type"], v["method"], v["endpoint_pattern"], v["mutation_type"] = string(findingTypes[i%len(findingTypes)]), methods[i%len(methods)], patterns[i%len(patterns)], mutations[i%len(mutations)]
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	m, err := TrainTriage(ctx, rows, DefaultTriageTrainConfig())
	if err != nil {
		t.Fatal(err)
	}
	data, err := MarshalTriageModel(m)
	if err != nil || m.Encoder.Dimension != 115 || len(data) > MaxTriageModelBytes {
		t.Fatal("maximum vocabulary exceeded bounded layout", m.Encoder.Dimension, len(data), err)
	}
	t.Logf("native v2 1000 examples/115 encoded features: %s, model %d bytes", time.Since(start), len(data))
}
