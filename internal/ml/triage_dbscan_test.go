package ml

import (
	"context"
	"errors"
	"math"
	"reflect"
	"testing"
	"time"
)

func triageTestAngle(angle float64) []float64 {
	v := make([]float64, 32)
	v[0], v[1] = math.Cos(angle), math.Sin(angle)
	return v
}

// A border shared by two core components deterministically joins the first one.
func TestTriageDBSCANSeparatesCoreBorderAndNoise(t *testing.T) {
	vectors := [][]float64{}
	for _, angle := range []float64{-.25, -.24, -.23, -.11, .11, .23, .24, .25, 0, math.Pi} {
		vectors = append(vectors, triageTestAngle(angle))
	}
	eps := 1 - math.Cos(.2)
	r, err := ClusterFindingEmbeddings(context.Background(), vectors, eps, 4)
	if err != nil {
		t.Fatal(err)
	}
	if r.State != "ready" || r.Clusters != 2 || r.Noise != 1 || r.Dimension != 32 || !reflect.DeepEqual(r.Assignments, []int{0, 0, 0, 0, 1, 1, 1, 1, 0, -1}) || !reflect.DeepEqual(r.Sizes, []int{5, 4}) || !reflect.DeepEqual(r.Core, []bool{true, true, true, true, true, true, true, true, false, false}) {
		t.Fatal(r)
	}
	again, err := ClusterFindingEmbeddings(context.Background(), vectors, eps, 4)
	if err != nil || !reflect.DeepEqual(r, again) {
		t.Fatal("DBSCAN changed on repeated canonical input", again, err)
	}
	for _, v := range vectors {
		for j := range v {
			v[j] *= 7
		}
	}
	scaled, err := ClusterFindingEmbeddings(context.Background(), vectors, eps, 4)
	if err != nil || !reflect.DeepEqual(r, scaled) {
		t.Fatal("cosine neighborhoods changed with vector magnitude", scaled, err)
	}
}

func TestTriageDBSCANCountsSelfAndIncludesEpsilonBoundary(t *testing.T) {
	for _, minSamples := range []int{2, 3} {
		r, err := ClusterFindingEmbeddings(context.Background(), [][]float64{triageTestAngle(.17), triageTestAngle(.17)}, 1e-20, minSamples)
		if err != nil || r.State != "ready" {
			t.Fatal(r, err)
		}
		if minSamples == 2 && (r.Clusters != 1 || r.Noise != 0 || !r.Core[0] || !r.Core[1]) || minSamples == 3 && (r.Clusters != 0 || r.Noise != 2 || r.Core[0] || r.Core[1]) {
			t.Fatal("incorrect self-inclusive density", r)
		}
	}
	a, b := make([]float64, 32), make([]float64, 32)
	a[0], b[1] = 1, 1
	r, err := ClusterFindingEmbeddings(context.Background(), [][]float64{a, b}, 1, 2)
	if err != nil || r.Clusters != 1 || r.Noise != 0 {
		t.Fatal("epsilon boundary excluded", r, err)
	}
	if a[0] != 1 || b[1] != 1 {
		t.Fatal("caller vectors mutated")
	}
}

func TestTriageDBSCANInsufficientDataAndAllNoise(t *testing.T) {
	for n := 0; n <= 2; n++ {
		vectors := [][]float64{}
		for i := 0; i < n; i++ {
			vectors = append(vectors, triageTestAngle(float64(i)*math.Pi))
		}
		r, err := ClusterFindingEmbeddings(context.Background(), vectors, .1, 2)
		if err != nil || r.Clusters != 0 || r.Noise != n || len(r.Assignments) != n || len(r.Core) != n {
			t.Fatal(r, err)
		}
		if n < 2 && (r.State != "insufficient_data" || r.ReasonCode != "INSUFFICIENT_EMBEDDINGS") || n == 2 && (r.State != "ready" || r.ReasonCode != "") {
			t.Fatal("absence of clusters confused with missing embeddings", r)
		}
	}
}

func TestTriageDBSCANRejectsInvalidVectorsAndLimits(t *testing.T) {
	cases := map[string][][]float64{
		"too_few_dimensions":  {make([]float64, 31)},
		"too_many_dimensions": {make([]float64, 4097)},
		"zero_vector":         {make([]float64, 32)},
		"mixed_dimensions":    {triageTestAngle(0), make([]float64, 33)},
		"nan":                 {triageTestAngle(0)},
		"infinity":            {triageTestAngle(0)},
		"unbounded_value":     {triageTestAngle(0)},
		"too_many_vectors":    make([][]float64, 201),
	}
	cases["nan"][0][0] = math.NaN()
	cases["infinity"][0][0] = math.Inf(1)
	cases["unbounded_value"][0][0] = 1e7
	for name, vectors := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ClusterFindingEmbeddings(context.Background(), vectors, .1, 2); err == nil {
				t.Fatal("invalid embedding input accepted")
			}
		})
	}
	for _, eps := range []float64{0, -1, 1.1, math.NaN(), math.Inf(1)} {
		if _, err := ClusterFindingEmbeddings(context.Background(), nil, eps, 2); !errors.Is(err, ErrTriageLimits) {
			t.Fatal("invalid epsilon accepted", eps, err)
		}
	}
	for _, minimum := range []int{-1, 0, 1, 201} {
		if _, err := ClusterFindingEmbeddings(context.Background(), nil, .1, minimum); !errors.Is(err, ErrTriageLimits) {
			t.Fatal("invalid density limit accepted", minimum, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := ClusterFindingEmbeddings(ctx, [][]float64{triageTestAngle(0)}, .1, 2); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored", err)
	}
}

func TestTriageDBSCANAcceptsMaximumBoundedInput(t *testing.T) {
	vectors := make([][]float64, 200)
	for i := range vectors {
		vectors[i] = make([]float64, 4096)
		vectors[i][0] = 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	start := time.Now()
	r, err := ClusterFindingEmbeddings(ctx, vectors, .1, 200)
	if err != nil || r.Clusters != 1 || r.Noise != 0 || r.Dimension != 4096 || !reflect.DeepEqual(r.Sizes, []int{200}) {
		t.Fatal(r, err)
	}
	t.Logf("200 vectors, 4096 dimensions: %s", time.Since(start))
}
