package model

import (
	"math"
	"strings"
	"testing"
	"time"
)

func TestMLConfigurationDefaultsBoundsAndExplicitZeroSeed(t *testing.T) {
	c, err := ResolveMLConfig(MLConfig{})
	if err != nil || c.Enabled() || c.IsolationForest.TrainingSamples != 64 || *c.IsolationForest.Seed != 42 || c.MaxControlRequests != 4096 {
		t.Fatal(c, err)
	}
	zero := int64(0)
	c.IsolationForest.Seed = &zero
	if out, err := ResolveMLConfig(c); err != nil || *out.IsolationForest.Seed != 0 {
		t.Fatal("explicit zero seed lost")
	}
	for _, change := range []func(*MLConfig){func(c *MLConfig) { c.IsolationForest.TrainingSamples = 31 }, func(c *MLConfig) { c.IsolationForest.TrainingSamples = 129 }, func(c *MLConfig) { c.IsolationForest.Threshold = .49 }, func(c *MLConfig) { c.Embeddings.Threshold = 1.51 }, func(c *MLConfig) { c.MaxControlRequests = 31 }, func(c *MLConfig) { c.MaxControlRequests = 100001 }, func(c *MLConfig) { c.IsolationForest.Threshold = math.NaN() }} {
		bad := c
		change(&bad)
		if _, err := ResolveMLConfig(bad); err == nil {
			t.Fatal("invalid config accepted", bad)
		}
	}
}

func TestSafeMLScoreIsBoundedAndIndependent(t *testing.T) {
	value := .9
	input := MLScore{Detector: "isolation_forest", State: "ready", Score: &value, Threshold: .65, AlgorithmVersion: "iforest-v1", FeatureSchemaVersion: 1, Seed: 42, Samples: 64, ScopeSHA256: strings.Repeat("a", 64), InputSHA256: strings.Repeat("b", 64), MeasuredAt: time.Now(), ExpiresAt: time.Now().Add(time.Minute), ReasonCode: "PRIVATE", Model: "PRIVATE", Limitations: []string{"PRIVATE"}}
	safe := SafeMLScore(&input)
	if safe == nil || safe.ReasonCode != "" || safe.Model != "" || len(safe.Limitations) != 2 {
		t.Fatal(safe)
	}
	*safe.Score = 0
	if *input.Score == 0 {
		t.Fatal("score alias")
	}
	for _, change := range []func(*MLScore){func(s *MLScore) { s.ScopeSHA256 = "bad" }, func(s *MLScore) { s.State = "unavailable" }, func(s *MLScore) { s.Score = nil }, func(s *MLScore) { s.AlgorithmVersion = "PRIVATE" }, func(s *MLScore) { s.Samples = 0 }, func(s *MLScore) { s.Threshold = math.Inf(1) }} {
		bad := input
		change(&bad)
		if SafeMLScore(&bad) != nil {
			t.Fatal("invalid score accepted")
		}
	}
}
