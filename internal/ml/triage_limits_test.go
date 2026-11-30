package ml

import (
	"context"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

// Dense bounded observations exercise every encoded numeric feature during fit.
func triageMaximumSamples() []model.MLTriageSample {
	template := triageTestSamples(true)
	rows := make([]model.MLTriageSample, 0, MaxTriageExamples)
	for _, split := range []string{"train", "validation", "test"} {
		n := 20
		if split == "train" {
			n = 960
		}
		for i := 0; i < n; i++ {
			s := template[i%len(template)]
			e := &s.Example
			key := fmt.Sprintf("max/%s/%d", split, i)
			e.FindingID, s.ReviewID = triageTestUUID(key), triageTestUUID("review/"+key)
			e.Split, e.GroupSHA256, e.InputSHA256 = split, triageTestDigest(fmt.Sprintf("max/%s/group/%d", split, i/4)), triageTestDigest(key)
			e.Label = "true_positive"
			if i%2 == 1 {
				e.Label = "false_positive"
			}
			priority := i % 4
			e.Priority = &priority
			e.Features = map[string]any{"finding_type": "SERVER_ERROR", "method": "GET"}
			for j, name := range triageNumericNames {
				value := float64(1 + (i*(j*2+3))%10000)
				if name == "candidate_status" || name == "control_status" {
					value = float64(100 + i%500)
				}
				e.Features[name] = value
			}
			e.Features["path_segments"] = priority + 1
			rows = append(rows, s)
		}
	}
	return rows
}

func TestTriageMaximumDatasetFitsWithinCallerBudget(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	config := DefaultTriageTrainConfig()
	config.RankIterations = 200
	start := time.Now()
	m, err := TrainTriage(ctx, triageMaximumSamples(), config)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := MarshalTriageModel(m)
	if err != nil || m.Summary.Samples.InputExamples != MaxTriageExamples || m.Summary.Classifier.State != "ready" || m.Summary.Ranker.State != "ready" || m.Summary.Ranker.TrainPairs != MaxTriagePairs || len(encoded) > MaxTriageModelBytes {
		t.Fatal("bounded training failed", m.Summary, len(encoded), err)
	}
	t.Logf("1000 examples, max rank iterations: %s, model %d bytes", time.Since(start), len(encoded))
}

// Cancellation occurs after work starts without relying on a scheduling race.
type triageCancelContext struct {
	context.Context
	cancel context.CancelFunc
	after  int
	calls  int
}

func newTriageCancelContext(after int) *triageCancelContext {
	ctx, cancel := context.WithCancel(context.Background())
	return &triageCancelContext{Context: ctx, cancel: cancel, after: after}
}

func (c *triageCancelContext) Err() error {
	c.calls++
	if c.calls >= c.after {
		c.cancel()
	}
	return c.Context.Err()
}

func TestTriageCancellationDuringFittingAndNeighborhoods(t *testing.T) {
	rows := triageTestSamples(true)
	for _, phase := range []struct {
		name  string
		after int
	}{
		{"canonicalization", 20},
		{"forest", 3*len(rows) + 12},
	} {
		t.Run(phase.name, func(t *testing.T) {
			ctx := newTriageCancelContext(phase.after)
			defer ctx.cancel()
			if m, err := TrainTriage(ctx, rows, DefaultTriageTrainConfig()); !errors.Is(err, context.Canceled) || m != nil {
				t.Fatal("partial fit escaped cancellation", err)
			}
		})
	}
	prepared, _, _, err := prepareTriage(context.Background(), rows)
	if err != nil {
		t.Fatal(err)
	}
	encoder := fitTriageEncoder(triageSplit(prepared, "train"))
	for i := range prepared {
		prepared[i].x = encodeTriage(encoder, prepared[i].observation)
	}
	train := triageSplit(prepared, "train")
	pairs, err := triageRankPairs(context.Background(), train, 42)
	if err != nil {
		t.Fatal(err)
	}
	rankCtx := newTriageCancelContext(5)
	defer rankCtx.cancel()
	if w, err := fitTriageRanker(rankCtx, train, pairs, 200, encoder.Dimension); !errors.Is(err, context.Canceled) || w != nil {
		t.Fatal("partial ranker escaped cancellation", err)
	}
	vectors := make([][]float64, 200)
	for i := range vectors {
		vectors[i] = make([]float64, 4096)
		vectors[i][0] = 1
	}
	clusterCtx := newTriageCancelContext(len(vectors) + 5)
	defer clusterCtx.cancel()
	if r, err := ClusterFindingEmbeddings(clusterCtx, vectors, .1, 2); !errors.Is(err, context.Canceled) || r.Assignments != nil {
		t.Fatal("partial clustering escaped cancellation", err)
	}
}

func TestTriageConfigDefaultsExplicitSeedAndBounds(t *testing.T) {
	config, err := ResolveTriageTrainConfig(model.MLTriageTrainConfig{})
	if err != nil || config.Seed != 0 || config.Trees != 32 || config.MaxDepth != 6 || config.RankIterations != 100 {
		t.Fatal("zero config did not preserve explicit seed zero", config, err)
	}
	for _, mutate := range []func(*model.MLTriageTrainConfig){
		func(c *model.MLTriageTrainConfig) { c.Seed = -1 },
		func(c *model.MLTriageTrainConfig) { c.Seed = math.MaxInt32 + 1 },
		func(c *model.MLTriageTrainConfig) { c.Trees = 7 },
		func(c *model.MLTriageTrainConfig) { c.Trees = 33 },
		func(c *model.MLTriageTrainConfig) { c.MaxDepth = 1 },
		func(c *model.MLTriageTrainConfig) { c.MaxDepth = 7 },
		func(c *model.MLTriageTrainConfig) { c.RankIterations = 19 },
		func(c *model.MLTriageTrainConfig) { c.RankIterations = 201 },
	} {
		c := DefaultTriageTrainConfig()
		mutate(&c)
		if _, err := ResolveTriageTrainConfig(c); !errors.Is(err, ErrTriageLimits) {
			t.Fatal("invalid training config accepted", c, err)
		}
	}
}

func TestTriageMissingValuesRemainDistinctFromObservedZeros(t *testing.T) {
	rows, _, _, err := prepareTriage(context.Background(), triageTestSamples(true))
	if err != nil {
		t.Fatal(err)
	}
	e := fitTriageEncoder(triageSplit(rows, "train"))
	observed, err := triageObservationFrom(&model.FindingFeatures{SchemaVersion: 1, InputSHA256: triageTestDigest("zero"), Values: map[string]any{"candidate_samples": 0, "method": "PATCH"}})
	if err != nil {
		t.Fatal(err)
	}
	missing, err := triageObservationFrom(&model.FindingFeatures{SchemaVersion: 1, InputSHA256: triageTestDigest("missing"), Missing: []string{"candidate_samples", "method"}})
	if err != nil {
		t.Fatal(err)
	}
	x, y := encodeTriage(e, observed), encodeTriage(e, missing)
	index := -1
	for i, n := range e.Numeric {
		if n.Name == "candidate_samples" {
			index = i * 2
		}
	}
	methodOffset := 2 * len(e.Numeric)
	for _, c := range e.Categorical {
		if c.Name == "method" {
			methodOffset += len(c.Vocabulary)
			break
		}
		methodOffset += len(c.Vocabulary) + 2
	}
	if index < 0 || x[index+1] != 0 || y[index+1] != 1 || x[methodOffset] != 1 || y[methodOffset+1] != 1 {
		t.Fatal("missing/unknown/observed values were conflated")
	}
}

func TestTriageUndefinedPrecisionPersistsAsOmittedValue(t *testing.T) {
	rows := triageTestSamples(false)
	for i := range rows {
		rows[i].Example.Label = "true_positive"
		if rows[i].Example.Split == "train" && i%5 == 0 || rows[i].Example.Split != "train" && i%3 == 0 {
			rows[i].Example.Label = "false_positive"
		}
	}
	m, err := TrainTriage(context.Background(), rows, DefaultTriageTrainConfig())
	if err != nil || m.Summary.Classifier.State != "ready" || m.Summary.Classifier.TestBaseline.Precision != nil || m.Summary.Classifier.ValidationBaseline.Precision != nil {
		t.Fatal("undefined baseline precision was fabricated", err)
	}
	if _, err := MarshalTriageModel(m); err != nil {
		t.Fatal("valid nullable metric did not persist", err)
	}
}
