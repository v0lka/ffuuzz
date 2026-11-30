package anomaly

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strings"

	"ffuuzz/internal/model"
)

const maxCompareBody = 8 << 20

func CompleteResponse(r model.ExchangeResult) bool {
	return r.Err == nil && r.ContextErr == nil && r.RequestSent && !r.BodyTruncated && r.StatusCode >= 100 && r.StatusCode <= 599
}

// LiveBaseline accepts only complete controls on the current target, with the
// same preparation prefix. Recorded or synthetic responses cannot supply it.
func LiveBaseline(controls []model.ExchangeResult, original model.RequestData, target string) *BaselineEntry {
	if len(controls) < 3 {
		return nil
	}
	times := make([]int64, len(controls))
	for i, r := range controls {
		if !CompleteResponse(r) || r.StatusCode >= 500 || r.DurationMs < 0 {
			return nil
		}
		times[i] = r.DurationMs
	}
	sort.Slice(times, func(i, j int) bool { return times[i] < times[j] })
	return &BaselineEntry{Method: original.Method, Endpoint: original.Path, P50Ms: times[len(times)/2], StatusCode: controls[0].StatusCode,
		Controls: controls, OriginalRequest: original, TargetURL: target}
}

func ready(b *BaselineEntry) bool { return b != nil && len(b.Controls) >= 3 }

func ruleID(kind, value string) string {
	h := sha256.Sum256([]byte(value))
	return kind + ":" + hex.EncodeToString(h[:16])
}

func formalHit(ex model.Exchange, r model.ExchangeResult, typ model.FindingType, rule string, details model.FindingDetails) AnomalyHit {
	details.RuleID, details.HTTPStatus, details.ObservedMs, details.TimeoutMs = rule, r.StatusCode, r.DurationMs, r.TimeoutMs
	return AnomalyHit{Type: typ, Method: ex.Request.Method, Endpoint: ex.Request.Path, Details: details, Exchange: ex, ResultBody: r.RespBody}
}

func IsFormalType(t model.FindingType) bool {
	switch t {
	case model.FindingLatencyRegression, model.FindingRegexMatch, model.FindingStatusCodeChange, model.FindingResponseSize, model.FindingHeaderChange,
		model.FindingResponseDiff, model.FindingConnectionError, model.FindingOpenRedirect, model.FindingReflection:
		return true
	}
	return false
}

func NeedsLiveBaseline(c model.AnomalyConfig) bool {
	return c.LatencyMultiplier > 1 || len(c.RegexPatterns) > 0 || c.DetectStatusCodeChanges || c.DetectResponseSize || c.DetectHeaderChanges || c.DetectDiff || c.DetectConnectionResets || c.DetectRedirects || c.DetectReflections
}

type StatusCodeChangeDetector struct{}

func (*StatusCodeChangeDetector) Detect(ex model.Exchange, r model.ExchangeResult, b *BaselineEntry, c model.AnomalyConfig) []AnomalyHit {
	if !c.DetectStatusCodeChanges || !CompleteResponse(r) || !ready(b) {
		return nil
	}
	contains := func(xs []int, v int) bool {
		for _, x := range xs {
			if x == v {
				return true
			}
		}
		return false
	}
	// Explicit deny has priority; a deny list restricts detection to its codes.
	denied := contains(c.StatusCodeBlacklist, r.StatusCode)
	if !denied && (len(c.StatusCodeBlacklist) > 0 || contains(c.StatusCodeWhitelist, r.StatusCode)) {
		return nil
	}
	for _, control := range b.Controls {
		if control.StatusCode == r.StatusCode {
			return nil
		}
	}
	return []AnomalyHit{formalHit(ex, r, model.FindingStatusCodeChange, fmt.Sprintf("status:%d", r.StatusCode), model.FindingDetails{BaselineStatus: b.StatusCode})}
}

type ResponseSizeDetector struct{}

func (*ResponseSizeDetector) Detect(ex model.Exchange, r model.ExchangeResult, b *BaselineEntry, c model.AnomalyConfig) []AnomalyHit {
	if !c.DetectResponseSize || !CompleteResponse(r) || !ready(b) {
		return nil
	}
	percent, sigma := c.ResponseSizePercent, c.ResponseSizeStdDev
	if math.IsNaN(percent) || math.IsInf(percent, 0) || math.IsNaN(sigma) || math.IsInf(sigma, 0) || percent < 0 || sigma < 0 {
		return nil
	}
	if percent == 0 && sigma == 0 {
		percent = 50
	}
	minDelta := c.ResponseSizeMinDelta
	if minDelta <= 0 {
		minDelta = 128
	}
	mean := 0.0
	for _, v := range b.Controls {
		mean += float64(len(v.RespBody))
	}
	mean /= float64(len(b.Controls))
	variance := 0.0
	for _, v := range b.Controls {
		d := float64(len(v.RespBody)) - mean
		variance += d * d
	}
	stddev := math.Sqrt(variance / float64(len(b.Controls)))
	delta := math.Abs(float64(len(r.RespBody)) - mean)
	if delta < float64(minDelta) {
		return nil
	}
	pct, z := 0.0, 0.0
	if mean > 0 {
		pct = delta / mean * 100
	}
	if stddev > 0 {
		z = delta / stddev
	}
	// Enabled thresholds must all pass. Zero variance never divides by zero.
	if percent > 0 && mean > 0 && pct <= percent {
		return nil
	}
	if sigma > 0 && stddev > 0 && z <= sigma {
		return nil
	}
	direction := "grow"
	if float64(len(r.RespBody)) < mean {
		direction = "shrink"
	}
	return []AnomalyHit{formalHit(ex, r, model.FindingResponseSize, "size:"+direction, model.FindingDetails{BaselineSize: int(mean), ObservedSize: len(r.RespBody), SizeDeltaPercent: pct, BaselineSizeStdDev: stddev, SizeStdDevs: z})}
}

func headerValue(h map[string][]string, name string) string {
	var values []string
	for key, vs := range h {
		if strings.EqualFold(key, name) {
			values = append(values, vs...)
		}
	}
	for i := range values {
		values[i] = strings.TrimSpace(values[i])
	}
	sort.Strings(values)
	return strings.Join(values, ", ")
}

type HeaderChangeDetector struct{}

func (*HeaderChangeDetector) Detect(ex model.Exchange, r model.ExchangeResult, b *BaselineEntry, c model.AnomalyConfig) []AnomalyHit {
	if !c.DetectHeaderChanges || !CompleteResponse(r) || !ready(b) {
		return nil
	}
	var hits []AnomalyHit
	for _, name := range []string{"Strict-Transport-Security", "Content-Security-Policy", "X-Content-Type-Options", "X-Frame-Options", "Referrer-Policy", "Permissions-Policy", "Access-Control-Allow-Origin", "Access-Control-Allow-Credentials", "Server", "X-Powered-By", "X-AspNet-Version", "X-AspNetMvc-Version", "X-Debug-Token"} {
		before, after := headerValue(b.Controls[0].RespHeaders, name), headerValue(r.RespHeaders, name)
		if before == after {
			continue
		}
		stable, allPresent := true, true
		for _, control := range b.Controls {
			v := headerValue(control.RespHeaders, name)
			stable = stable && v == before
			allPresent = allPresent && v != ""
		}
		kind := "changed"
		if after == "" && allPresent {
			kind = "removed"
		} else if !stable {
			continue
		} else if before == "" {
			kind = "added"
		}
		rule := "header:" + strings.ToLower(name) + ":" + kind
		if kind != "removed" {
			rule += ":" + ruleID("value", after)
		}
		details := model.FindingDetails{HeaderName: http.CanonicalHeaderKey(name), HeaderChange: kind, BaselineHeaderValue: boundedText(before, 2048), ObservedHeaderValue: boundedText(after, 2048)}
		if strings.HasPrefix(name, "Access-Control-") {
			details.CORSOrigin = boundedText(headerValue(ex.Request.Headers, "Origin"), 2048)
			details.CORSCredentialsSent = r.CredentialsSent
		}
		hits = append(hits, formalHit(ex, r, model.FindingHeaderChange, rule, details))
	}
	return hits
}

func boundedText(v string, n int) string {
	// Metadata outlives the response lease and must not pin a large header allocation.
	return strings.Clone(v[:min(len(v), n)])
}
