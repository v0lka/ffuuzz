package ml

import (
	"context"
	"encoding/json"

	"ffuuzz/internal/model"
)

// TrainTriage fits train rows only and evaluates frozen held-out review snapshots.
func TrainTriage(ctx context.Context, samples []model.MLTriageSample, config model.MLTriageTrainConfig) (*model.MLTriageModel, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cfg, err := ResolveTriageTrainConfig(config)
	if err != nil {
		return nil, err
	}
	rows, digest, duplicates, err := prepareTriage(ctx, samples)
	if err != nil {
		return nil, err
	}
	train := triageSplit(rows, "train")
	encoder := fitTriageEncoder(train)
	if encoder.Dimension > MaxTriageFeatures {
		return nil, ErrTriageLimits
	}
	for i := range rows {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rows[i].x = encodeTriage(encoder, rows[i].observation)
	}
	train, validation, test := triageSplit(rows, "train"), triageSplit(rows, "validation"), triageSplit(rows, "test")
	counts := model.MLTriageDatasetCounts{InputExamples: len(samples), DuplicatesRemoved: duplicates, Train: triageCounts(train), Validation: triageCounts(validation), Test: triageCounts(test)}
	m := &model.MLTriageModel{Encoder: encoder, Summary: model.MLTriageSummary{
		SchemaVersion: 1, FeatureSchemaVersion: TriageFeatureSchemaVersion, AlgorithmVersion: TriageAlgorithmVersion,
		State: "insufficient_data", Advisory: true, LabelSource: "human_review", DatasetSHA256: digest,
		Config: cfg, Samples: counts, Limitations: triageLimitations(),
		Classifier:      model.MLTriageClassifierSummary{State: "insufficient_data", AlgorithmVersion: TriageClassifierVersion, TrainSamples: len(train)},
		Ranker:          model.MLTriageRankerSummary{State: "insufficient_data", AlgorithmVersion: TriageRankerVersion},
		FeatureCoverage: &model.MLTriageFeatureCoverage{Train: triageFeatureCoverage(train), Validation: triageFeatureCoverage(validation), Test: triageFeatureCoverage(test)},
	}}
	if len(train) > 0 {
		m.ClassifierPrior = float64(counts.Train.FalsePositive) / float64(len(train))
	}
	classifier := &m.Summary.Classifier
	classifier.ReasonCode = triageClassifierReason(train, validation, test)
	if classifier.ReasonCode == "" {
		m.Forest, err = fitTriageForest(ctx, train, cfg)
		if err != nil {
			return nil, err
		}
		classifier.State = "ready"
		for i, split := range [][]triageRow{validation, test} {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			scores, baseline := make([]float64, len(split)), make([]float64, len(split))
			for j, row := range split {
				scores[j] = predictTriageForest(m.Forest, row.x)
				baseline[j] = m.ClassifierPrior
			}
			actual, majority := triageClassificationMetrics(split, scores), triageClassificationMetrics(split, baseline)
			if i == 0 {
				classifier.Validation, classifier.ValidationBaseline = &actual, &majority
			} else {
				classifier.Test, classifier.TestBaseline = &actual, &majority
			}
		}
	}
	// Explicit priority supervision remains independent of classification labels.
	ranker := &m.Summary.Ranker
	priorityTrain, priorityValidation, priorityTest := triagePriorityRows(train), triagePriorityRows(validation), triagePriorityRows(test)
	ranker.TrainSamples = len(priorityTrain)
	ranker.ReasonCode = triageRankerReason(train, validation, test)
	if ranker.ReasonCode == "" {
		pairs, pairErr := triageRankPairs(ctx, priorityTrain, cfg.Seed)
		if pairErr != nil {
			return nil, pairErr
		}
		ranker.TrainPairs = len(pairs)
		if len(pairs) < 32 {
			ranker.ReasonCode = "TRAIN_PRIORITY_PAIRS"
		} else {
			m.RankWeights, err = fitTriageRanker(ctx, priorityTrain, pairs, cfg.RankIterations, encoder.Dimension)
			if err != nil {
				return nil, err
			}
			ranker.State = "ready"
			v, metricErr := triageRankingMetrics(ctx, priorityValidation, m.RankWeights)
			if metricErr != nil {
				return nil, metricErr
			}
			t, metricErr := triageRankingMetrics(ctx, priorityTest, m.RankWeights)
			if metricErr != nil {
				return nil, metricErr
			}
			ranker.Validation, ranker.Test = &v, &t
		}
	}
	if classifier.State == "ready" || ranker.State == "ready" {
		m.Summary.State = "ready"
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.Summary.ModelDigest, err = triageModelDigest(m)
	if err != nil {
		return nil, err
	}
	if err := ValidateTriageModel(m); err != nil {
		return nil, err
	}
	return m, nil
}

// PredictTriage never changes the finding or uses any previously predicted label.
func PredictTriage(ctx context.Context, m *model.MLTriageModel, features *model.FindingFeatures) (model.MLTriagePrediction, error) {
	if err := ctx.Err(); err != nil {
		return model.MLTriagePrediction{}, err
	}
	if err := ValidateTriageModel(m); err != nil {
		return model.MLTriagePrediction{}, err
	}
	if features == nil || features.SchemaVersion != m.Summary.FeatureSchemaVersion {
		return model.MLTriagePrediction{}, ErrTriageFeatures
	}
	o, err := triageObservationFrom(features)
	if err != nil {
		return model.MLTriagePrediction{}, err
	}
	p := model.MLTriagePrediction{SchemaVersion: 1, FeatureSchemaVersion: m.Summary.FeatureSchemaVersion, Advisory: true, ModelDigest: m.Summary.ModelDigest, InputSHA256: features.InputSHA256, Limitations: triageLimitations(), Classifier: model.MLTriageClassifierPrediction{State: m.Summary.Classifier.State, ReasonCode: m.Summary.Classifier.ReasonCode}, Ranker: model.MLTriageRankerPrediction{State: m.Summary.Ranker.State, ReasonCode: m.Summary.Ranker.ReasonCode}}
	if o.missingCandidate {
		p.Classifier.State, p.Ranker.State = "insufficient_data", "insufficient_data"
		p.Classifier.ReasonCode, p.Ranker.ReasonCode = "CANDIDATE_OBSERVATION_MISSING", "CANDIDATE_OBSERVATION_MISSING"
		return p, nil
	}
	x := encodeTriage(m.Encoder, o)
	if p.Classifier.State == "ready" {
		score := predictTriageForest(m.Forest, x)
		p.Classifier.FalsePositiveScore = &score
		p.Classifier.PredictedLabel = "true_positive"
		if score >= .5 {
			p.Classifier.PredictedLabel = "false_positive"
		}
	}
	if p.Ranker.State == "ready" {
		score := triageDot(m.RankWeights, x)
		p.Ranker.PriorityScore = &score
	}
	if err := ctx.Err(); err != nil {
		return model.MLTriagePrediction{}, err
	}
	return p, nil
}

// This typed copy is the only public projection; mutable fitted arrays stay private.
func TriageSummary(m *model.MLTriageModel) model.MLTriageSummary {
	if ValidateTriageModel(m) != nil {
		return model.MLTriageSummary{SchemaVersion: 1, FeatureSchemaVersion: TriageFeatureSchemaVersion, AlgorithmVersion: TriageAlgorithmVersion, State: "unavailable", Advisory: true, Limitations: triageLimitations()}
	}
	data, _ := json.Marshal(m.Summary)
	var summary model.MLTriageSummary
	_ = json.Unmarshal(data, &summary)
	return summary
}
