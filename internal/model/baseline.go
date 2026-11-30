package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"time"
)

const BaselineSchemaVersion = 1

// Statistics evolve independently of request identity and legacy snapshots.
const BaselineStatisticsVersion = 1

// Bound profile work and serialized metadata independently of replay budgets.
const MaxBaselineSamples = 1000

type BaselineConfig struct {
	MaxAgeSeconds int `json:"max_age_seconds,omitempty"`
}

func (c BaselineConfig) MaxAge() time.Duration {
	seconds := c.MaxAgeSeconds
	if seconds <= 0 || seconds > 86400 {
		seconds = 900
	}
	return time.Duration(seconds) * time.Second
}

// BaselineContextHash changes when replay or freshness policy changes.
func (c CampaignConfig) BaselineContextHash() string {
	ignored := append([]string(nil), c.Anomaly.DiffIgnoreJSONPaths...)
	sort.Strings(ignored)
	rules := c.ExtractionRules
	if len(rules) == 0 {
		rules = nil
	}
	policy := struct {
		Version       int
		Target        string
		TimeoutMs     int64
		StopRedirect  bool
		Rules         []ExtractionRule
		IgnoreJSON    []string
		MaxAgeSeconds int64
	}{BaselineSchemaVersion, c.Target.BaseURL, c.Limits.ReqTimeoutMs, c.Anomaly.DetectRedirects, rules, ignored, int64(c.Baseline.MaxAge() / time.Second)}
	data, _ := json.Marshal(policy)
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

// BaselineMetric contains measurements from one set of live controls.
type BaselineMetric struct {
	Min    float64  `json:"min"`
	Max    float64  `json:"max"`
	P50    float64  `json:"p50"`
	P90    *float64 `json:"p90,omitempty"`
	P99    *float64 `json:"p99,omitempty"`
	Mean   float64  `json:"mean"`
	StdDev float64  `json:"stddev"`
}

// BaselineSnapshot is historical metadata, not fresh detector/triage controls.
// Requests, credentials and complete response bodies are not stored here.
type BaselineSnapshot struct {
	SchemaVersion int                 `json:"schema_version"`
	Source        string              `json:"source"`
	CampaignID    string              `json:"campaign_id"`
	RequestKey    string              `json:"request_key"`
	TargetHash    string              `json:"target_hash"`
	ContextHash   string              `json:"context_hash"`
	RecordingID   string              `json:"recording_id"`
	Method        string              `json:"method"`
	Endpoint      string              `json:"endpoint"`
	PrefixLength  int                 `json:"prefix_length"`
	MeasuredAt    time.Time           `json:"measured_at"`
	ExpiresAt     time.Time           `json:"expires_at"`
	Quality       string              `json:"quality"`
	Reasons       []string            `json:"reasons,omitempty"`
	SampleCount   int                 `json:"sample_count"`
	StatusCodes   []int               `json:"status_codes,omitempty"`
	Headers       map[string][]string `json:"headers,omitempty"`
	JSONShapes    []map[string]string `json:"json_shapes,omitempty"`
	BodySHA256    []string            `json:"body_sha256,omitempty"`
	LatencyMs     *BaselineMetric     `json:"latency_ms,omitempty"`
	ResponseSize  *BaselineMetric     `json:"response_size,omitempty"`
	// Missing statistics_version identifies snapshots written before tail metrics.
	StatisticsVersion  int                       `json:"statistics_version,omitempty"`
	StatusDistribution []BaselineStatusFrequency `json:"status_distribution,omitempty"`
}

// BaselineStatusFrequency counts healthy controls, not vulnerability likelihood.
type BaselineStatusFrequency struct {
	StatusCode int `json:"status_code"`
	Count      int `json:"count"`
}

// BaselineMetricComparison describes a signed deviation from fresh controls.
type BaselineMetricComparison struct {
	Baseline          BaselineMetric `json:"baseline"`
	Observed          float64        `json:"observed"`
	ZScore            *float64       `json:"z_score,omitempty"`
	ZScoreUnavailable string         `json:"z_score_unavailable,omitempty"`
}

// BaselineComparison is descriptive evidence; it never changes formal verdicts.
// StatusFraction is the empirical frequency in this small control sample.
type BaselineComparison struct {
	StatisticsVersion  int                       `json:"statistics_version"`
	SampleCount        int                       `json:"sample_count"`
	LatencyMs          BaselineMetricComparison  `json:"latency_ms"`
	ResponseSize       BaselineMetricComparison  `json:"response_size"`
	StatusDistribution []BaselineStatusFrequency `json:"status_distribution"`
	ObservedStatus     int                       `json:"observed_status"`
	StatusCount        int                       `json:"status_count"`
	StatusFraction     float64                   `json:"status_fraction"`
}

func BaselineHashValid(value string) bool {
	decoded, err := hex.DecodeString(value)
	return err == nil && len(value) == 64 && len(decoded) == 32 && hex.EncodeToString(decoded) == value
}

func (s BaselineSnapshot) Validate() error {
	if s.SchemaVersion != BaselineSchemaVersion || s.Source != "live_control" || s.CampaignID == "" || !BaselineHashValid(s.RequestKey) || !BaselineHashValid(s.TargetHash) || !BaselineHashValid(s.ContextHash) || s.PrefixLength < 1 || s.MeasuredAt.IsZero() || s.MeasuredAt.Year() < 1970 || s.MeasuredAt.Year() > 2261 || s.ExpiresAt.Before(s.MeasuredAt) {
		return fmt.Errorf("invalid baseline identity, version or measurement time")
	}
	switch s.Quality {
	case "ready", "variable", "limited":
		if s.SampleCount < 3 || len(s.StatusCodes) == 0 || s.LatencyMs == nil || s.ResponseSize == nil {
			return fmt.Errorf("baseline has insufficient live measurements")
		}
	case "unavailable":
		if s.SampleCount != 0 || len(s.Reasons) == 0 {
			return fmt.Errorf("unavailable baseline has invalid measurement metadata")
		}
	default:
		return fmt.Errorf("unknown baseline quality")
	}
	if s.ExpiresAt.Sub(s.MeasuredAt) > 24*time.Hour {
		return fmt.Errorf("baseline max age exceeds policy limit")
	}
	for _, metric := range []*BaselineMetric{s.LatencyMs, s.ResponseSize} {
		if metric == nil {
			continue
		}
		values := []float64{metric.Min, metric.Max, metric.P50, metric.Mean, metric.StdDev}
		// Optional tails stay absent for old measurements; never invent history.
		if (metric.P90 == nil) != (metric.P99 == nil) {
			return fmt.Errorf("incomplete baseline quantiles")
		}
		if metric.P90 != nil {
			values = append(values, *metric.P90, *metric.P99)
			if *metric.P90 < metric.P50 || *metric.P99 < *metric.P90 || *metric.P99 > metric.Max {
				return fmt.Errorf("inconsistent baseline quantiles")
			}
		}
		for _, value := range values {
			if value < 0 || math.IsNaN(value) || math.IsInf(value, 0) {
				return fmt.Errorf("invalid baseline metric")
			}
		}
		if metric.Min > metric.Max || metric.P50 < metric.Min || metric.P50 > metric.Max || metric.Mean < metric.Min || metric.Mean > metric.Max {
			return fmt.Errorf("inconsistent baseline metric")
		}
	}
	for _, status := range s.StatusCodes {
		if status < 100 || status >= 500 {
			return fmt.Errorf("invalid live baseline status")
		}
	}
	return s.validateStatistics()
}

// Validate additive statistics without invalidating the original identity key.
func (s BaselineSnapshot) validateStatistics() error {
	switch s.StatisticsVersion {
	case 0:
		if len(s.StatusDistribution) != 0 || s.LatencyMs != nil && s.LatencyMs.P90 != nil || s.ResponseSize != nil && s.ResponseSize.P90 != nil {
			return fmt.Errorf("baseline statistics version missing")
		}
		return nil
	case BaselineStatisticsVersion:
		if s.SampleCount < 3 || s.SampleCount > MaxBaselineSamples || s.LatencyMs == nil || s.ResponseSize == nil || s.LatencyMs.P90 == nil || s.ResponseSize.P90 == nil || len(s.StatusDistribution) != len(s.StatusCodes) {
			return fmt.Errorf("incomplete baseline statistics")
		}
	default:
		return fmt.Errorf("unknown baseline statistics version")
	}

	// Require sorted unique statuses and an exact count of all measured controls.
	total, previous := 0, 0
	for i, frequency := range s.StatusDistribution {
		if frequency.StatusCode <= previous || frequency.StatusCode != s.StatusCodes[i] || frequency.Count <= 0 || frequency.Count > s.SampleCount-total {
			return fmt.Errorf("invalid baseline status distribution")
		}
		total += frequency.Count
		previous = frequency.StatusCode
	}
	if total != s.SampleCount {
		return fmt.Errorf("incomplete baseline status distribution")
	}
	return nil
}

func (s BaselineSnapshot) Current(now time.Time) bool {
	return s.Validate() == nil && (s.Quality == "ready" || s.Quality == "variable") && !now.Before(s.MeasuredAt) && now.Before(s.ExpiresAt)
}
