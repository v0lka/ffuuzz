package ml

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math"
	"reflect"
	"testing"

	"ffuuzz/internal/model"
)

// These fixtures were captured from the unmodified deployed v1 implementation.
const triageFrozenLegacyModel = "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"
const triageFrozenLegacyPredictions = "eNrtVdlq3EAQ/Bc9b5a5u3t/xRgxR489RJYUHSZO8L+nlRCHwL7E2JBAQOhheqqqj1Lr5mu35nt+iP0jL2ubxu6iT13luO0L91dCsTy2dVqeusu27HzqHqbCQ1/aHa9bd+k0hmyMMrVkD+SxxlCUMUA1paI1aZs4W1MSWiZT0GtyCRhSQDRQsDt1bZz3rV/vo/HhYHTeVFJMxZI2IceSgvEmY+QEOXvJVR70FQgTZlVAmcRR6RoLi6Qw5iGua6uNl+4i9W5xYyFeOJYnidY4rNzP09q29njUPC0SVmfrjddaBwXaGfRgT928cGl549IPMfEgJEcTXrDd86lb4vjxus68tGlp29NPhQ/2HBwqIEDwFCx5EPzQHpoApd1rd7l5aXc/jcNBImTDD3FJ4tMeh4NwH2VCR31FbuxjltO0xCPNq7WdunHaev48D5NIpXZwfD9cHgT5RWA8lnlq49bfLdM+t/GuPxDLJK8cd2FsY+FZbvGYubt9Pv31LnJIGlRirYrP3rikMCRyvsQYbUBjHaImpUKwIRAlF4G0qpQTOA9gXu0iGbG41RI6Qmu1v2ai37F/6CJ1FgXU1hnJ1AIo7/7b6L1sFCJjBYUlBgrgS/VVJyii4EqWARR2JfpaFQA52RrV+kpYSkjF1ajp9cvoWBAAXlkkhYBvvIv0WWvngrI2yIeh4L+F3s1CVdyCTFWpzJSs/LAKBR99MBV8cDVwCd7DMYZgsSLFkJBMUCQgVvXVFvIo3vllIXrrTWTPSgcdyID0x2pl/lkT3X4DGzsRww=="

func triageLegacyFixture(t *testing.T, encoded string) []byte {
	t.Helper()
	compressed, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	r, err := zlib.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	}()
	data, err := io.ReadAll(io.LimitReader(r, MaxTriageModelBytes+1))
	if err != nil || len(data) > MaxTriageModelBytes {
		t.Fatal("invalid frozen artifact", err)
	}
	return data
}

func TestTriageFrozenLegacyModelKeepsBytesDigestAndPredictions(t *testing.T) {
	encoded := triageLegacyFixture(t, triageFrozenLegacyModel)
	m, err := UnmarshalTriageModel(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if m.Summary.FeatureSchemaVersion != 1 || m.Summary.FeatureCoverage != nil || m.Encoder.Version != "triage-tabular-v1" {
		t.Fatal("legacy interpretation changed")
	}
	again, err := MarshalTriageModel(m)
	if err != nil || !bytes.Equal(again, encoded) {
		t.Fatal("legacy bytes or checksum changed", err)
	}
	public := TriageSummary(m)
	if !reflect.DeepEqual(public, m.Summary) {
		t.Fatal("legacy public receipt changed")
	}
	rows := triageTestSamples(true)
	digest, err := TriageDatasetDigest(context.Background(), rows)
	if err != nil || digest != m.Summary.DatasetSHA256 {
		t.Fatal("legacy snapshot digest changed", digest, err)
	}
	predictions := []model.MLTriagePrediction{}
	for _, row := range rows[:4] {
		p, err := PredictTriage(context.Background(), m, triageTestFeatures(row.Example))
		if err != nil {
			t.Fatal(err)
		}
		predictions = append(predictions, p)
	}
	expectedJSON := triageLegacyFixture(t, triageFrozenLegacyPredictions)
	var expected []model.MLTriagePrediction
	if err := json.Unmarshal(expectedJSON, &expected); err != nil {
		t.Fatal(err)
	}
	if len(predictions) != len(expected) {
		t.Fatal("legacy prediction count changed")
	}
	for i := range predictions {
		got, want := predictions[i].Ranker.PriorityScore, expected[i].Ranker.PriorityScore
		if got == nil || want == nil {
			continue // The complete JSON comparison below still checks missing scores.
		}
		// Fused multiply-add can shift dot products by a few ULPs across CPUs.
		tolerance := 8 * math.Abs(math.Nextafter(*want, math.Inf(1))-*want)
		if math.IsNaN(*got) || math.IsInf(*got, 0) || math.Abs(*got-*want) > tolerance {
			t.Fatalf("legacy ranker score %d changed: got %.17g, want %.17g", i, *got, *want)
		}
		// Normalize only the checked score; every other JSON byte stays exact.
		predictions[i].Ranker.PriorityScore = want
	}
	actual, err := json.Marshal(predictions)
	if err != nil || !bytes.Equal(actual, expectedJSON) {
		t.Fatal("legacy scores or receipts changed", err)
	}
	if _, err := PredictTriage(context.Background(), m, triageTestCurrentFeatures(rows[0].Example)); !errors.Is(err, ErrTriageFeatures) {
		t.Fatal("legacy model silently reinterpreted v2 input", err)
	}
}
