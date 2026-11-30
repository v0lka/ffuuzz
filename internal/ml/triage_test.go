package ml

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

func triageTestDigest(text string) string {
	h := sha256.Sum256([]byte(text))
	return hex.EncodeToString(h[:])
}
func triageTestUUID(text string) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(text)).String()
}

func triageTestSamples(withPriority bool) []model.MLTriageSample {
	rows := []model.MLTriageSample{}
	for _, split := range []string{"train", "validation", "test"} {
		n := 12
		if split == "train" {
			n = 40
		}
		for i := 0; i < n; i++ {
			key := fmt.Sprintf("%s/%d", split, i)
			label := "true_positive"
			value := float64(10 + i%3)
			if i%2 == 1 {
				label = "false_positive"
				value = 1000 + float64(i%3)
			}
			priority := i % 4
			e := model.DatasetExample{SchemaVersion: 1, FeatureSchemaVersion: 1, FindingID: triageTestUUID("finding/" + key), Label: label, ReviewRevision: 1, Split: split, GroupSHA256: triageTestDigest(fmt.Sprintf("group/%s/%d", split, i/3)), InputSHA256: triageTestDigest("input/" + key), Features: map[string]any{"finding_type": "SERVER_ERROR", "method": "GET", "candidate_latency_ms": value, "candidate_body_bytes": value * 2, "path_segments": priority + 1, "candidate_samples": 3}}
			if withPriority {
				e.Priority = &priority
			}
			rows = append(rows, model.MLTriageSample{Example: e, ReviewID: triageTestUUID("review/" + key), Source: "human_review"})
		}
	}
	return rows
}

func cloneTriageSamples(in []model.MLTriageSample) []model.MLTriageSample {
	b, _ := json.Marshal(in)
	var out []model.MLTriageSample
	_ = json.Unmarshal(b, &out)
	return out
}
func triageTestFeatures(e model.DatasetExample) *model.FindingFeatures {
	return &model.FindingFeatures{SchemaVersion: e.FeatureSchemaVersion, InputSHA256: e.InputSHA256, Values: e.Features, Missing: e.Missing}
}

func triageTestCurrentFeatures(e model.DatasetExample) *model.FindingFeatures {
	copy := cloneTriageSamples([]model.MLTriageSample{{Example: e}})[0].Example
	f := triageTestFeatures(copy)
	f.SchemaVersion = 2
	f.InputSHA256 = triageTestDigest("current/" + f.InputSHA256)
	if e.FeatureSchemaVersion == 1 {
		f.Missing = append(f.Missing, triageNewFeatureNames...)
	}
	return f
}

func TestTriageLearnsBothHumanTargetsDeterministically(t *testing.T) {
	samples := triageTestSamples(true)
	cfg := DefaultTriageTrainConfig()
	m, err := TrainTriage(context.Background(), samples, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if m.Summary.State != "ready" || m.Summary.Classifier.State != "ready" || m.Summary.Ranker.State != "ready" || len(m.Forest) != 32 || m.Summary.Samples.Train.Examples != 40 {
		t.Fatal(m.Summary)
	}
	if m.Summary.Classifier.Test.BalancedAccuracy < .8 || m.Summary.Classifier.Test.AUROC < .8 || m.Summary.Ranker.Test.PairwiseAccuracy < .8 || m.Summary.Ranker.Test.NDCG10 < m.Summary.Ranker.Test.BaselineNDCG10 {
		t.Fatal("supervised signal not learned", m.Summary)
	}
	encoded, err := MarshalTriageModel(m)
	if err != nil || len(encoded) > MaxTriageModelBytes {
		t.Fatal(err)
	}
	restored, err := UnmarshalTriageModel(encoded)
	if err != nil {
		t.Fatal(err)
	}
	for i, j := 0, len(samples)-1; i < j; i, j = i+1, j-1 {
		samples[i], samples[j] = samples[j], samples[i]
	}
	other, err := TrainTriage(context.Background(), samples, cfg)
	if err != nil {
		t.Fatal(err)
	}
	again, _ := MarshalTriageModel(other)
	if string(encoded) != string(again) {
		t.Fatal("input ordering changed fitted model")
	}
	for _, e := range triageTestSamples(true)[:4] {
		p, err := PredictTriage(context.Background(), restored, triageTestCurrentFeatures(e.Example))
		if err != nil || p.Classifier.FalsePositiveScore == nil || p.Ranker.PriorityScore == nil || !p.Advisory || p.Classifier.PredictedLabel != e.Example.Label {
			t.Fatal(p, err)
		}
	}
	public := TriageSummary(m)
	data, _ := json.Marshal(public)
	for _, forbidden := range []string{"encoder", "forest", "rank_weights", "vocabulary", "finding_id", "review_id"} {
		if strings.Contains(string(data), `"`+forbidden+`"`) {
			t.Fatal("private fitted parameters leaked", forbidden)
		}
	}
	public.Limitations[0] = "modified"
	*public.Classifier.Test.Precision = 0
	if ValidateTriageModel(m) != nil {
		t.Fatal("public projection aliases fitted model")
	}
}

func TestTriageFittingNeverLearnsHoldoutValuesOrLabels(t *testing.T) {
	a := triageTestSamples(true)
	b := cloneTriageSamples(a)
	for i := range b {
		if b[i].Example.Split != "train" {
			b[i].Example.Features["method"] = "PATCH"
			b[i].Example.Features["candidate_latency_ms"] = 900000.0
			priority := 3 - *b[i].Example.Priority
			b[i].Example.Priority = &priority
			if b[i].Example.Label == "true_positive" {
				b[i].Example.Label = "false_positive"
			} else {
				b[i].Example.Label = "true_positive"
			}
		}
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
		t.Fatal("holdout contaminated fit or dataset digest omitted it")
	}
	for _, category := range m1.Encoder.Categorical {
		for _, v := range category.Vocabulary {
			if v == "PATCH" {
				t.Fatal("holdout vocabulary learned")
			}
		}
	}
}

func TestTriageInsufficientComponentsPersistWithoutFakeScores(t *testing.T) {
	for _, scenario := range []string{"empty", "small", "no_priorities", "one_class", "missing_validation", "one_priority", "no_class_groups"} {
		t.Run(scenario, func(t *testing.T) {
			rows := triageTestSamples(true)
			switch scenario {
			case "empty":
				rows = nil
			case "small":
				rows = rows[:3]
			case "no_priorities":
				rows = triageTestSamples(false)
			case "one_class":
				for i := range rows {
					rows[i].Example.Label = "true_positive"
				}
			case "missing_validation":
				rows = append(rows[:40], rows[52:]...)
			case "one_priority":
				for i := range rows {
					p := 2
					rows[i].Example.Priority = &p
				}
			case "no_class_groups":
				for i := range rows {
					if rows[i].Example.Split == "train" {
						rows[i].Example.GroupSHA256 = triageTestDigest("one_group")
					}
				}
			}
			m, err := TrainTriage(context.Background(), rows, DefaultTriageTrainConfig())
			if err != nil {
				t.Fatal(err)
			}
			classifierReady := scenario == "no_priorities" || scenario == "one_priority"
			rankerReady := scenario == "one_class"
			if (m.Summary.Classifier.State == "ready") != classifierReady || (m.Summary.Ranker.State == "ready") != rankerReady {
				t.Fatal(m.Summary)
			}
			data, err := MarshalTriageModel(m)
			if err != nil {
				t.Fatal(err)
			}
			m, err = UnmarshalTriageModel(data)
			if err != nil {
				t.Fatal(err)
			}
			f := triageTestCurrentFeatures(triageTestSamples(false)[0].Example)
			p, err := PredictTriage(context.Background(), m, f)
			if err != nil {
				t.Fatal(err)
			}
			if (p.Classifier.FalsePositiveScore != nil) != classifierReady || (p.Ranker.PriorityScore != nil) != rankerReady {
				t.Fatal("fake scores", p)
			}
		})
	}
}

func TestTriageDuplicateGuardsUseIdentityNotLossyFeatures(t *testing.T) {
	for _, scenario := range []string{"same_features", "exact_duplicate", "conflicting_exact_input", "cross_split_input", "cross_split_group", "duplicate_finding", "duplicate_review"} {
		t.Run(scenario, func(t *testing.T) {
			rows := triageTestSamples(false)
			var want error
			switch scenario {
			case "same_features":
				for i := range rows {
					rows[i].Example.Features = rows[0].Example.Features
				}
			case "exact_duplicate", "conflicting_exact_input":
				id, review := rows[1].Example.FindingID, rows[1].ReviewID
				rows[1] = rows[0]
				rows[1].Example.FindingID, rows[1].ReviewID = id, review
				if scenario == "conflicting_exact_input" {
					rows[1].Example.Label = "false_positive"
					want = ErrTriageConflict
				}
			case "cross_split_input":
				rows[40].Example.InputSHA256 = rows[0].Example.InputSHA256
				want = ErrTriageLeakage
			case "cross_split_group":
				rows[40].Example.GroupSHA256 = rows[0].Example.GroupSHA256
				want = ErrTriageLeakage
			case "duplicate_finding":
				rows[1].Example.FindingID = rows[0].Example.FindingID
				want = ErrTriageDataset
			case "duplicate_review":
				rows[1].ReviewID = rows[0].ReviewID
				want = ErrTriageDataset
			}
			m, err := TrainTriage(context.Background(), rows, DefaultTriageTrainConfig())
			if !errors.Is(err, want) {
				t.Fatal(err, want)
			}
			if err != nil {
				return
			}
			if scenario == "same_features" && (m.Summary.Samples.DuplicatesRemoved != 0 || m.Summary.Classifier.State != "ready") {
				t.Fatal("legitimate identical features rejected")
			}
			if scenario == "exact_duplicate" && m.Summary.Samples.DuplicatesRemoved != 1 {
				t.Fatal("exact input counted twice")
			}
		})
	}
}

func TestTriageRejectsInvalidSourcesFeaturesAndBounds(t *testing.T) {
	for _, scenario := range []string{"model_label", "review_id", "schema", "digest", "label", "priority", "revision", "nan", "infinity", "negative_count", "status", "unknown_key", "private_category", "contradictory_missing", "limit", "config"} {
		t.Run(scenario, func(t *testing.T) {
			rows := triageTestSamples(true)
			cfg := DefaultTriageTrainConfig()
			switch scenario {
			case "model_label":
				rows[0].Source = "model"
			case "review_id":
				rows[0].ReviewID = "bad"
			case "schema":
				rows[0].Example.FeatureSchemaVersion = 3
			case "digest":
				rows[0].Example.InputSHA256 = "bad"
			case "label":
				rows[0].Example.Label = "unknown"
			case "priority":
				p := 4
				rows[0].Example.Priority = &p
			case "revision":
				rows[0].Example.ReviewRevision = 0
			case "nan":
				rows[0].Example.Features["candidate_latency_ms"] = math.NaN()
			case "infinity":
				rows[0].Example.Features["candidate_latency_ms"] = math.Inf(1)
			case "negative_count":
				rows[0].Example.Features["candidate_samples"] = -1
			case "status":
				rows[0].Example.Features["candidate_status"] = 700
			case "unknown_key":
				rows[0].Example.Features["PRIVATE_INPUT"] = "PRIVATE_VALUE"
			case "private_category":
				rows[0].Example.Features["method"] = "PRIVATE_VALUE"
			case "contradictory_missing":
				rows[0].Example.Missing = []string{"method"}
			case "limit":
				rows = make([]model.MLTriageSample, 1001)
			case "config":
				cfg.Trees = 100
			}
			if _, err := TrainTriage(context.Background(), rows, cfg); err == nil || strings.Contains(err.Error(), "PRIVATE") {
				t.Fatal("invalid input admitted or leaked", err)
			}
		})
	}
}

func TestTriageCancellationAndMissingObservation(t *testing.T) {
	rows := triageTestSamples(true)
	m, err := TrainTriage(context.Background(), rows, DefaultTriageTrainConfig())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := TrainTriage(ctx, rows, DefaultTriageTrainConfig()); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := PredictTriage(ctx, m, triageTestFeatures(rows[0].Example)); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	f := &model.FindingFeatures{SchemaVersion: 2, InputSHA256: triageTestDigest("missing"), Missing: []string{"candidate_observation"}}
	p, err := PredictTriage(context.Background(), m, f)
	if err != nil || p.Classifier.FalsePositiveScore != nil || p.Ranker.PriorityScore != nil || p.Classifier.ReasonCode != "CANDIDATE_OBSERVATION_MISSING" {
		t.Fatal(p, err)
	}
	// Cancellation during computation discards the entire partial model.
	ctx, cancel = context.WithTimeout(context.Background(), time.Nanosecond)
	defer cancel()
	if _, err := TrainTriage(ctx, rows, DefaultTriageTrainConfig()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestTriageKnownEvaluationMetrics(t *testing.T) {
	rows := []triageRow{}
	for i, label := range []string{"false_positive", "true_positive", "false_positive", "true_positive"} {
		rows = append(rows, triageRow{sample: model.MLTriageSample{Example: model.DatasetExample{Label: label, GroupSHA256: fmt.Sprint(i)}}})
	}
	for _, scenario := range []struct {
		name           string
		scores         []float64
		auc, ap, brier float64
	}{{"perfect", []float64{1, 0, 1, 0}, 1, 1, 0}, {"tied", []float64{.5, .5, .5, .5}, .5, .5, .25}, {"reversed", []float64{0, 1, 0, 1}, 0, .5, 1}} {
		t.Run(scenario.name, func(t *testing.T) {
			m := triageClassificationMetrics(rows, scenario.scores)
			if math.Abs(m.AUROC-scenario.auc) > 1e-12 || math.Abs(m.AveragePrecision-scenario.ap) > 1e-12 || math.Abs(m.Brier-scenario.brier) > 1e-12 {
				t.Fatal(m)
			}
		})
	}
}

// Restoring samples through JSON preserves the exact manifest used at fit time.
func TestTriageDatasetDigestMatchesFitAfterSnapshotRoundTrip(t *testing.T) {
	rows := triageTestSamples(true)
	rows[0].Example.Missing = []string{"control_status", "control_latency_ms"}
	m, err := TrainTriage(context.Background(), rows, DefaultTriageTrainConfig())
	if err != nil {
		t.Fatal(err)
	}
	restored := cloneTriageSamples(rows)
	for i, j := 0, len(restored)-1; i < j; i, j = i+1, j-1 {
		restored[i], restored[j] = restored[j], restored[i]
	}
	digest, err := TriageDatasetDigest(context.Background(), restored)
	if err != nil || digest != m.Summary.DatasetSHA256 {
		t.Fatal("restored snapshot does not match fitted dataset", digest, err)
	}
	rows[0].Example.ReviewRevision++
	changed, err := TriageDatasetDigest(context.Background(), rows)
	if err != nil || changed == digest {
		t.Fatal("review revision was omitted from dataset digest", err)
	}
	rows[0].Source = "model"
	if _, err := TriageDatasetDigest(context.Background(), rows); !errors.Is(err, ErrTriageDataset) {
		t.Fatal("digest bypassed snapshot validation", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := TriageDatasetDigest(ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatal("digest ignored cancellation", err)
	}
}
