// Package anomaly implements detectors that identify abnormal responses during fuzzing.
package anomaly

import (
	"context"
	"errors"
	"math"
	"net"
	"os"
	"regexp"

	"github.com/rs/zerolog"

	"ffuuzz/internal/model"
)

// AnomalyHit represents a detected anomaly from a single exchange.
//
// Detector implementations populate Type, Method, Endpoint, Details, Exchange
// and ResultBody. The worker enriches each hit after detection with
// per-session context (HitExchangeIndex, OriginalRequest, OpsByExchange) so
// the original request endpoint is preserved and so the artifact payload can
// pinpoint which exchange triggered the finding.
type AnomalyHit struct {
	Type       model.FindingType
	Method     string
	Endpoint   string
	Details    model.FindingDetails
	Exchange   model.Exchange
	ResultBody []byte

	// Filled by the worker (not by detectors):
	OriginalRequest          model.RequestData              // pre-mutation request for diff-based payload
	HitExchangeIndex         int                            // index of this hit's exchange in the session
	MutationTrace            *model.MutationTrace           // generated candidate metadata; never consumed by detectors
	RequestBeforeReplay      *model.RequestData             `json:"-"` // private generated input for stable deduplication
	SignaturePrefix          []model.Exchange               `json:"-"` // private generated preparation, without fresh replay values
	SignatureExtractionRules []model.ResponseExtractionRule `json:"-"` // private ordered policy, never extracted values
	OpsByExchange            [][]string                     // operators applied per exchange across the session
	ControlSession           *model.RecordingSession        // restored request, or original sequence for a sequence proof
	SequenceCriterion        *model.SequenceCriterion       // explicit sequence proof, with an independent control index
}

// BaselineEntry holds per-endpoint baseline data.
type BaselineEntry struct {
	Method     string
	Endpoint   string
	P50Ms      int64
	StatusCode int
	// Controls are fresh, complete responses for this exact request and prefix.
	Controls        []model.ExchangeResult
	OriginalRequest model.RequestData
	TargetURL       string
}

// Detector checks a replay result against baseline for anomalies.
type Detector interface {
	Detect(ex model.Exchange, result model.ExchangeResult, baseline *BaselineEntry, cfg model.AnomalyConfig) []AnomalyHit
}

// TimeoutDetector flags exchanges that exceeded the request timeout.
type TimeoutDetector struct{}

func (d *TimeoutDetector) Detect(ex model.Exchange, result model.ExchangeResult, _ *BaselineEntry, cfg model.AnomalyConfig) []AnomalyHit {
	if result.Err == nil || result.ContextErr != nil || !result.RequestSent {
		return nil
	}
	if result.FailurePhase != model.PhaseResponseHeaders && result.FailurePhase != model.PhaseResponseBody {
		return nil
	}
	// DNS/connect errors, including a failure following a redirect, do not
	// establish that the target stalled while processing this request.
	var dnsErr *net.DNSError
	var opErr *net.OpError
	if errors.As(result.Err, &dnsErr) || (errors.As(result.Err, &opErr) && opErr.Op == "dial") {
		return nil
	}

	if isTimeoutError(result.Err) {
		return []AnomalyHit{{
			Type:     model.FindingTimeout,
			Method:   ex.Request.Method,
			Endpoint: ex.Request.Path,
			Details: model.FindingDetails{
				ObservedMs:   result.DurationMs,
				TimeoutMs:    result.TimeoutMs,
				TimeoutPhase: result.FailurePhase,
				HTTPStatus:   result.StatusCode,
			},
			Exchange:   ex,
			ResultBody: result.RespBody,
		}}
	}
	return nil
}

// ServerErrorDetector flags exchanges that returned HTTP 5xx status codes.
type ServerErrorDetector struct{}

func (d *ServerErrorDetector) Detect(ex model.Exchange, result model.ExchangeResult, baseline *BaselineEntry, cfg model.AnomalyConfig) []AnomalyHit {
	if !cfg.Detect5xx || !CompleteResponse(result) {
		return nil
	}
	if result.StatusCode < 500 || result.StatusCode > 599 {
		return nil
	}
	// Recorded status is advisory. Only fresh controls on the current target
	// can establish whether this error was introduced by the mutation.
	baselineStatus := 0
	if baseline != nil {
		baselineStatus = baseline.StatusCode
	}

	return []AnomalyHit{{
		Type:     model.FindingServerError,
		Method:   ex.Request.Method,
		Endpoint: ex.Request.Path,
		Details: model.FindingDetails{
			HTTPStatus:     result.StatusCode,
			ObservedMs:     result.DurationMs,
			TimeoutMs:      result.TimeoutMs,
			BaselineStatus: baselineStatus,
		},
		Exchange:   ex,
		ResultBody: result.RespBody,
	}}
}

// LatencyDetector flags exchanges whose latency exceeds the baseline by a configured multiplier.
type LatencyDetector struct{}

func (d *LatencyDetector) Detect(ex model.Exchange, result model.ExchangeResult, baseline *BaselineEntry, cfg model.AnomalyConfig) []AnomalyHit {
	if !CompleteResponse(result) || baseline == nil || baseline.P50Ms < 0 {
		return nil
	}
	multiplier := cfg.LatencyMultiplier
	if multiplier <= 1 || math.IsNaN(multiplier) || math.IsInf(multiplier, 0) {
		return nil
	}
	base := math.Max(1, float64(baseline.P50Ms))
	minMs, delta := cfg.LatencyMinMs, cfg.LatencyMinDeltaMs
	if minMs <= 0 {
		minMs = 100
	}
	if delta <= 0 {
		delta = 100
	}
	threshold := math.Max(base*multiplier, math.Max(float64(minMs), base+float64(delta)))
	for _, control := range baseline.Controls {
		threshold = math.Max(threshold, float64(control.DurationMs)+float64(delta))
	}
	if float64(result.DurationMs) <= threshold {
		return nil
	}

	return []AnomalyHit{{
		Type:     model.FindingLatencyRegression,
		Method:   ex.Request.Method,
		Endpoint: ex.Request.Path,
		Details: model.FindingDetails{
			BaselineMs: baseline.P50Ms,
			ObservedMs: result.DurationMs,
			HTTPStatus: result.StatusCode, TimeoutMs: result.TimeoutMs,
			RuleID: "latency", LatencyThresholdMs: threshold,
		},
		Exchange:   ex,
		ResultBody: result.RespBody,
	}}
}

// RegexDetector flags exchanges whose response body matches configured patterns.
type RegexDetector struct {
	compiled []*regexp.Regexp
}

// NewRegexDetector compiles regex patterns once at campaign start.
// Invalid patterns are logged and skipped.
func NewRegexDetector(patterns []string, logger zerolog.Logger) *RegexDetector {
	d := &RegexDetector{}
	seen := map[string]bool{}
	for _, p := range patterns {
		if seen[p] {
			continue
		}
		seen[p] = true
		if len(d.compiled) >= 64 {
			break
		}
		if len(p) > 4096 {
			continue
		}
		re, err := regexp.Compile(p)
		if err != nil {
			logger.Warn().Str("pattern", p).Err(err).Msg("invalid regex pattern, skipping")
			continue
		}
		d.compiled = append(d.compiled, re)
	}
	return d
}

func (d *RegexDetector) Detect(ex model.Exchange, result model.ExchangeResult, baseline *BaselineEntry, _ model.AnomalyConfig) []AnomalyHit {
	if !CompleteResponse(result) || len(d.compiled) == 0 || len(result.RespBody) == 0 || len(result.RespBody) > maxCompareBody {
		return nil
	}

	var hits []AnomalyHit
	for _, re := range d.compiled {
		loc := re.FindIndex(result.RespBody)
		if loc == nil || loc[0] == loc[1] {
			continue
		}
		seen := false
		if baseline != nil {
			for _, control := range baseline.Controls {
				if re.Match(control.RespBody) {
					seen = true
					break
				}
			}
		}
		if seen {
			continue
		}
		hits = append(hits, AnomalyHit{
			Type:     model.FindingRegexMatch,
			Method:   ex.Request.Method,
			Endpoint: ex.Request.Path,
			Details: model.FindingDetails{
				HTTPStatus:    result.StatusCode,
				ObservedMs:    result.DurationMs,
				RegexPattern:  re.String(),
				MatchOffset:   loc[0],
				MatchSnippet:  matchSnippet(result.RespBody, loc[0], loc[1]),
				BodyTotalSize: len(result.RespBody),
				TimeoutMs:     result.TimeoutMs, RuleID: ruleID("regex", re.String()),
			},
			Exchange:   ex,
			ResultBody: result.RespBody,
		})
	}
	return hits
}

// matchSnippetWindow controls how many bytes around a regex match are stored
// in FindingDetails.MatchSnippet so analysts can quickly see context without
// reading the full artifact body.
const matchSnippetWindow = 256

// matchSnippet returns up to matchSnippetWindow bytes around the [start, end)
// match location, truncating safely at the body boundaries.
func matchSnippet(body []byte, start, end int) string {
	if start < 0 || start > len(body) {
		return ""
	}
	from := start - matchSnippetWindow/2
	if from < 0 {
		from = 0
	}
	to := from + matchSnippetWindow
	if to > len(body) {
		to = len(body)
	}
	return string(body[from:to])
}

// MultiDetector runs all enabled detectors and collects results.
type MultiDetector struct {
	detectors []Detector
}

// NewMultiDetector creates a MultiDetector with all enabled anomaly detectors
// based on the supplied configuration.
func NewMultiDetector(cfg model.AnomalyConfig, logger zerolog.Logger) *MultiDetector {
	md := &MultiDetector{}
	// Always check for timeouts
	md.detectors = append(md.detectors, &TimeoutDetector{})
	if cfg.Detect5xx {
		md.detectors = append(md.detectors, &ServerErrorDetector{})
	}
	if cfg.LatencyMultiplier > 0 {
		md.detectors = append(md.detectors, &LatencyDetector{})
	}
	if len(cfg.RegexPatterns) > 0 {
		md.detectors = append(md.detectors, NewRegexDetector(cfg.RegexPatterns, logger))
	}
	if cfg.DetectStatusCodeChanges {
		md.detectors = append(md.detectors, &StatusCodeChangeDetector{})
	}
	if cfg.DetectResponseSize {
		md.detectors = append(md.detectors, &ResponseSizeDetector{})
	}
	if cfg.DetectHeaderChanges {
		md.detectors = append(md.detectors, &HeaderChangeDetector{})
	}
	if cfg.DetectDiff {
		md.detectors = append(md.detectors, &DiffDetector{})
	}
	if cfg.DetectConnectionResets {
		md.detectors = append(md.detectors, &ConnectionResetDetector{})
	}
	if cfg.DetectRedirects {
		md.detectors = append(md.detectors, &RedirectDetector{})
	}
	if cfg.DetectReflections {
		md.detectors = append(md.detectors, &ReflectionDetector{})
	}
	return md
}

func (md *MultiDetector) Detect(ex model.Exchange, result model.ExchangeResult, baseline *BaselineEntry, cfg model.AnomalyConfig) []AnomalyHit {
	var hits []AnomalyHit
	for _, d := range md.detectors {
		hits = append(hits, d.Detect(ex, result, baseline, cfg)...)
	}
	// Descriptive scores use fresh controls and never create or confirm hits.
	if len(hits) > 0 && CompleteResponse(result) && result.DurationMs >= 0 {
		if profile := freshStatistics(baseline); profile != nil {
			for i := range hits {
				hits[i].Details.Statistics = profile.compare(result)
			}
		}
	}
	return hits
}

// isTimeoutError checks whether an error represents a timeout condition,
// using typed errors, including errors wrapped by fmt.Errorf or url.Error.
func isTimeoutError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	if os.IsTimeout(err) {
		return true
	}
	return false
}
