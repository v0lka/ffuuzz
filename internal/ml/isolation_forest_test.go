package ml

import (
	"context"
	"errors"
	"math"
	"testing"
)

// Real observations are passed individually; aggregate moments cannot fit trees.
func TestIsolationForestDeterministicOutlierSeparation(t *testing.T) {
	values := make([][]float64, 64)
	for i := range values {
		values[i] = []float64{float64(i % 17), float64(i % 13), float64(i % 7)}
	}
	a, err := FitIsolationForest(context.Background(), values, 42)
	if err != nil {
		t.Fatal(err)
	}
	b, err := FitIsolationForest(context.Background(), values, 42)
	if err != nil {
		t.Fatal(err)
	}
	inside, err := a.Score([]float64{8, 6, 3})
	if err != nil {
		t.Fatal(err)
	}
	outside, err := a.Score([]float64{1000, 1000, 1000})
	if err != nil {
		t.Fatal(err)
	}
	if outside <= inside || outside < 0.6 || inside < 0 || outside > 1 {
		t.Fatal(inside, outside)
	}
	for _, v := range append(values, []float64{1000, 1000, 1000}) {
		x, _ := a.Score(v)
		y, _ := b.Score(v)
		if x != y {
			t.Fatal("nondeterminism", x, y)
		}
	}
}
func TestIsolationForestRejectsInsufficientDegenerateAndMalformed(t *testing.T) {
	values := make([][]float64, 32)
	for i := range values {
		values[i] = []float64{1, 1}
	}
	if _, err := FitIsolationForest(context.Background(), values[:31], 42); !errors.Is(err, ErrInsufficientSamples) {
		t.Fatal(err)
	}
	if _, err := FitIsolationForest(context.Background(), values, 42); !errors.Is(err, ErrDegenerateSamples) {
		t.Fatal(err)
	}
	values[0] = []float64{math.NaN(), 1}
	if _, err := FitIsolationForest(context.Background(), values, 42); !errors.Is(err, ErrInvalidVector) {
		t.Fatal(err)
	}
	values[0] = []float64{0, 1}
	f, err := FitIsolationForest(context.Background(), values, 42)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range [][]float64{{1}, {math.Inf(1), 1}, {math.NaN(), 1}} {
		if _, err := f.Score(v); !errors.Is(err, ErrInvalidVector) {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := FitIsolationForest(ctx, values, 42); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
