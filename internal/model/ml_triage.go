package model

// Training consumes verified immutable human-review snapshots, never predictions.
type MLTriageSample struct {
	Example  DatasetExample `json:"example"`
	ReviewID string         `json:"review_id"`
	Source   string         `json:"source"`
}

// Zero-valued numeric limits use defaults; seed zero is an explicit valid seed.
type MLTriageTrainConfig struct {
	Seed           int64 `json:"seed"`
	Trees          int   `json:"trees"`
	MaxDepth       int   `json:"max_depth"`
	RankIterations int   `json:"rank_iterations"`
}

type MLTriageSplitCounts struct {
	Examples            int `json:"examples"`
	Groups              int `json:"groups"`
	TruePositive        int `json:"true_positive"`
	FalsePositive       int `json:"false_positive"`
	TruePositiveGroups  int `json:"true_positive_groups"`
	FalsePositiveGroups int `json:"false_positive_groups"`
	PriorityExamples    int `json:"priority_examples"`
	PriorityGroups      int `json:"priority_groups"`
	PriorityLevels      int `json:"priority_levels"`
}

type MLTriageDatasetCounts struct {
	InputExamples     int                 `json:"input_examples"`
	DuplicatesRemoved int                 `json:"duplicates_removed"`
	Train             MLTriageSplitCounts `json:"train"`
	Validation        MLTriageSplitCounts `json:"validation"`
	Test              MLTriageSplitCounts `json:"test"`
}

// The positive class in these metrics is the human false_positive label.
type MLClassificationMetrics struct {
	Examples         int      `json:"examples"`
	Groups           int      `json:"groups"`
	TruePositive     int      `json:"true_positive"`
	FalsePositive    int      `json:"false_positive"`
	TrueNegative     int      `json:"true_negative"`
	FalseNegative    int      `json:"false_negative"`
	Accuracy         float64  `json:"accuracy"`
	BalancedAccuracy float64  `json:"balanced_accuracy"`
	Precision        *float64 `json:"precision,omitempty"`
	Recall           float64  `json:"recall"`
	F1               float64  `json:"f1"`
	AUROC            float64  `json:"auroc"`
	AveragePrecision float64  `json:"average_precision"`
	Brier            float64  `json:"brier"`
}

type MLRankingMetrics struct {
	Examples                 int     `json:"examples"`
	Groups                   int     `json:"groups"`
	ComparablePairs          int     `json:"comparable_pairs"`
	NDCG10                   float64 `json:"ndcg_at_10"`
	PairwiseAccuracy         float64 `json:"pairwise_accuracy"`
	BaselineNDCG10           float64 `json:"baseline_ndcg_at_10"`
	BaselinePairwiseAccuracy float64 `json:"baseline_pairwise_accuracy"`
}

type MLTriageClassifierSummary struct {
	State              string                   `json:"state"`
	ReasonCode         string                   `json:"reason_code,omitempty"`
	AlgorithmVersion   string                   `json:"algorithm_version"`
	TrainSamples       int                      `json:"train_samples"`
	Validation         *MLClassificationMetrics `json:"validation,omitempty"`
	Test               *MLClassificationMetrics `json:"test,omitempty"`
	ValidationBaseline *MLClassificationMetrics `json:"validation_baseline,omitempty"`
	TestBaseline       *MLClassificationMetrics `json:"test_baseline,omitempty"`
}

type MLTriageRankerSummary struct {
	State            string            `json:"state"`
	ReasonCode       string            `json:"reason_code,omitempty"`
	AlgorithmVersion string            `json:"algorithm_version"`
	TrainSamples     int               `json:"train_samples"`
	TrainPairs       int               `json:"train_pairs"`
	Validation       *MLRankingMetrics `json:"validation,omitempty"`
	Test             *MLRankingMetrics `json:"test,omitempty"`
}

// Coverage counts fitted examples after dedup, retaining their source schema.
type MLTriageSplitFeatureCoverage struct {
	LegacyExamples  int            `json:"legacy_examples"`
	CurrentExamples int            `json:"current_examples"`
	Present         map[string]int `json:"present"`
}

type MLTriageFeatureCoverage struct {
	Train      MLTriageSplitFeatureCoverage `json:"train"`
	Validation MLTriageSplitFeatureCoverage `json:"validation"`
	Test       MLTriageSplitFeatureCoverage `json:"test"`
}

// Public summaries deliberately contain no encoder, trees, weights or identities.
type MLTriageSummary struct {
	SchemaVersion        int                       `json:"schema_version"`
	FeatureSchemaVersion int                       `json:"feature_schema_version"`
	AlgorithmVersion     string                    `json:"algorithm_version"`
	State                string                    `json:"state"`
	Advisory             bool                      `json:"advisory"`
	LabelSource          string                    `json:"label_source"`
	DatasetSHA256        string                    `json:"dataset_sha256"`
	ModelDigest          string                    `json:"model_digest"`
	Config               MLTriageTrainConfig       `json:"config"`
	Samples              MLTriageDatasetCounts     `json:"samples"`
	Classifier           MLTriageClassifierSummary `json:"classifier"`
	Ranker               MLTriageRankerSummary     `json:"ranker"`
	Limitations          []string                  `json:"limitations"`
	FeatureCoverage      *MLTriageFeatureCoverage  `json:"feature_coverage,omitempty"`
}

type MLTriageClassifierPrediction struct {
	State              string   `json:"state"`
	ReasonCode         string   `json:"reason_code,omitempty"`
	FalsePositiveScore *float64 `json:"false_positive_score,omitempty"`
	PredictedLabel     string   `json:"predicted_label,omitempty"`
}

type MLTriageRankerPrediction struct {
	State         string   `json:"state"`
	ReasonCode    string   `json:"reason_code,omitempty"`
	PriorityScore *float64 `json:"priority_score,omitempty"`
}

type MLTriagePrediction struct {
	SchemaVersion        int                          `json:"schema_version"`
	FeatureSchemaVersion int                          `json:"feature_schema_version"`
	Advisory             bool                         `json:"advisory"`
	ModelDigest          string                       `json:"model_digest"`
	InputSHA256          string                       `json:"input_sha256"`
	Classifier           MLTriageClassifierPrediction `json:"classifier"`
	Ranker               MLTriageRankerPrediction     `json:"ranker"`
	Limitations          []string                     `json:"limitations"`
}

// Only bounded numeric parameters and fixed categorical vocabulary are persisted.
type MLTriageNumericEncoding struct {
	Name  string  `json:"name"`
	Mean  float64 `json:"mean"`
	Scale float64 `json:"scale"`
}

type MLTriageCategoricalEncoding struct {
	Name       string   `json:"name"`
	Vocabulary []string `json:"vocabulary"`
}

type MLTriageEncoder struct {
	Version     string                        `json:"version"`
	Dimension   int                           `json:"dimension"`
	Numeric     []MLTriageNumericEncoding     `json:"numeric"`
	Categorical []MLTriageCategoricalEncoding `json:"categorical"`
}

// Trees use indices instead of pointers; leaves have feature/left/right equal -1.
type MLTriageTreeNode struct {
	Feature       int     `json:"feature"`
	Threshold     float64 `json:"threshold"`
	Left          int     `json:"left"`
	Right         int     `json:"right"`
	FalsePositive int     `json:"false_positive"`
	Samples       int     `json:"samples"`
}

type MLTriageTree struct {
	Nodes []MLTriageTreeNode `json:"nodes"`
}

// This entire fitted object is private storage; REST exposes MLTriageSummary only.
type MLTriageModel struct {
	Summary         MLTriageSummary `json:"summary"`
	Encoder         MLTriageEncoder `json:"encoder"`
	Forest          []MLTriageTree  `json:"forest,omitempty"`
	RankWeights     []float64       `json:"rank_weights,omitempty"`
	ClassifierPrior float64         `json:"classifier_prior"`
}

// Assignments refer to the caller's canonical finding-ID order; -1 means noise.
type MLDBSCANResult struct {
	SchemaVersion    int     `json:"schema_version"`
	AlgorithmVersion string  `json:"algorithm_version"`
	State            string  `json:"state"`
	ReasonCode       string  `json:"reason_code,omitempty"`
	Epsilon          float64 `json:"epsilon"`
	MinSamples       int     `json:"min_samples"`
	Dimension        int     `json:"dimension"`
	Assignments      []int   `json:"assignments"`
	Core             []bool  `json:"core"`
	Sizes            []int   `json:"sizes"`
	Clusters         int     `json:"clusters"`
	Noise            int     `json:"noise"`
}
