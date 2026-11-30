package anomaly

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"math"
	"net"
	"net/http"
	"strings"
	"syscall"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

func liveTestBaseline(body string) *BaselineEntry {
	controls := make([]replayer.ExchangeResult, 3)
	for i := range controls {
		controls[i] = makeResult(200, 10, nil, []byte(body))
		controls[i].RespHeaders = http.Header{"Content-Security-Policy": {"default-src 'self'"}}
	}
	return LiveBaseline(controls, model.RequestData{Method: "GET", Path: "/target", Query: "q=original"}, "https://target.test")
}

func TestLatencyFiniteAbsoluteAndLiveNoise(t *testing.T) {
	ex := makeExchange("GET", "/target")
	b := liveTestBaseline("")
	d := &LatencyDetector{}
	for _, mult := range []float64{0, -1, 1, math.NaN(), math.Inf(1), math.MaxFloat64} {
		if len(d.Detect(ex, makeResult(200, 500, nil, nil), b, model.AnomalyConfig{LatencyMultiplier: mult})) != 0 {
			t.Fatalf("invalid/overflow multiplier %g", mult)
		}
	}
	cfg := model.AnomalyConfig{LatencyMultiplier: 3}
	for _, ms := range []int64{0, 30, 100, 110} {
		if len(d.Detect(ex, makeResult(200, ms, nil, nil), b, cfg)) != 0 {
			t.Fatal("small delta noise")
		}
	}
	if len(d.Detect(ex, makeResult(200, 300, nil, nil), b, cfg)) != 1 {
		t.Fatal("missed regression")
	}
	b.Controls[2].DurationMs = 250
	if len(d.Detect(ex, makeResult(200, 300, nil, nil), b, cfg)) != 0 {
		t.Fatal("ambient latency spike accepted")
	}
	b = liveTestBaseline("")
	b.P50Ms = 0
	if len(d.Detect(ex, makeResult(200, 300, nil, nil), b, cfg)) != 1 {
		t.Fatal("zero-millisecond live baseline cannot detect large delay")
	}
}

func TestRegexBaselineSpecificPatternsAndBoundedEvidence(t *testing.T) {
	ex := makeExchange("GET", "/target")
	b := liveTestBaseline("usual error banner")
	d := NewRegexDetector([]string{"error", "fatal", "panic", "^", strings.Repeat("x", 4097)}, zerolog.Nop())
	hits := d.Detect(ex, makeResult(200, 5, nil, []byte("error fatal panic")), b, model.AnomalyConfig{})
	if len(hits) != 2 || hits[0].Details.RuleID == hits[1].Details.RuleID {
		t.Fatalf("pattern loss/noise: %+v", hits)
	}
	long := NewRegexDetector([]string{"x+"}, zerolog.Nop()).Detect(ex, makeResult(200, 5, nil, []byte(strings.Repeat("x", 10000))), b, model.AnomalyConfig{})
	if len(long) != 1 || len(long[0].Details.MatchSnippet) > 256 {
		t.Fatal("unbounded match snippet")
	}
}

func TestStatusCodesListsAndLiveVariations(t *testing.T) {
	ex := makeExchange("GET", "/target")
	b := liveTestBaseline("")
	d := &StatusCodeChangeDetector{}
	c := model.AnomalyConfig{DetectStatusCodeChanges: true}
	r := makeResult(403, 10, nil, nil)
	if len(d.Detect(ex, r, b, c)) != 1 {
		t.Fatal("missing change")
	}
	c.StatusCodeWhitelist = []int{403}
	if len(d.Detect(ex, r, b, c)) != 0 {
		t.Fatal("whitelist ignored")
	}
	c.StatusCodeBlacklist = []int{403}
	if len(d.Detect(ex, r, b, c)) != 1 {
		t.Fatal("deny must override allow")
	}
	c.StatusCodeBlacklist = []int{404}
	if len(d.Detect(ex, r, b, c)) != 0 {
		t.Fatal("deny restriction ignored")
	}
	c.StatusCodeBlacklist = nil
	c.StatusCodeWhitelist = nil
	b.Controls[2].StatusCode = 403
	if len(d.Detect(ex, r, b, c)) != 0 {
		t.Fatal("normal status variation flagged")
	}
}

func TestResponseSizeZeroVarianceAndAbsoluteFloor(t *testing.T) {
	ex := makeExchange("GET", "/target")
	d := &ResponseSizeDetector{}
	b := liveTestBaseline(strings.Repeat("a", 100))
	c := model.AnomalyConfig{DetectResponseSize: true, ResponseSizePercent: 50, ResponseSizeStdDev: 3}
	for _, n := range []int{0, 101, 200, 227} {
		if len(d.Detect(ex, makeResult(200, 10, nil, []byte(strings.Repeat("x", n))), b, c)) != 0 {
			t.Fatal("size noise/floor ignored")
		}
	}
	if len(d.Detect(ex, makeResult(200, 10, nil, []byte(strings.Repeat("x", 300))), b, c)) != 1 {
		t.Fatal("missing size regression")
	}
	b = liveTestBaseline("")
	hits := d.Detect(ex, makeResult(200, 10, nil, []byte(strings.Repeat("x", 300))), b, c)
	if len(hits) != 1 {
		t.Fatal("empty baseline")
	}
	if _, err := json.Marshal(hits[0].Details); err != nil {
		t.Fatal("non-finite evidence", err)
	}
	b = liveTestBaseline(strings.Repeat("x", 100))
	b.Controls[0].RespBody = []byte(strings.Repeat("x", 500))
	b.Controls[1].RespBody = []byte(strings.Repeat("x", 900))
	if len(d.Detect(ex, makeResult(200, 10, nil, []byte(strings.Repeat("x", 750))), b, c)) != 0 {
		t.Fatal("variable body normal variation flagged")
	}
}

func TestHeadersCaseDynamicValuesAndCORS(t *testing.T) {
	ex := makeExchange("GET", "/target")
	b := liveTestBaseline("")
	c := model.AnomalyConfig{DetectHeaderChanges: true}
	d := &HeaderChangeDetector{}
	r := makeResult(200, 10, nil, nil)
	r.RespHeaders = http.Header{"content-security-policy": {"default-src 'self'"}, "Date": {"anything"}}
	if len(d.Detect(ex, r, b, c)) != 0 {
		t.Fatal("case/date noise")
	}
	r.RespHeaders.Del("content-security-policy") // Del canonicalizes; raw test map needs direct delete.
	delete(r.RespHeaders, "content-security-policy")
	if hits := d.Detect(ex, r, b, c); len(hits) != 1 || hits[0].Details.HeaderChange != "removed" {
		t.Fatal("security header removal missed")
	}
	b.Controls[1].RespHeaders["Content-Security-Policy"] = []string{"nonce-varying"}
	r.RespHeaders["Content-Security-Policy"] = []string{"nonce-other"}
	if len(d.Detect(ex, r, b, c)) != 0 {
		t.Fatal("dynamic policy flagged")
	}
	r.RespHeaders["Access-Control-Allow-Origin"] = []string{"https://input.test"}
	r.RespHeaders["Access-Control-Allow-Credentials"] = []string{"true"}
	ex.Request.Headers = http.Header{"Origin": {"https://input.test"}}
	r.CredentialsSent = true
	if hits := d.Detect(ex, r, b, c); len(hits) != 2 || hits[0].Details.CORSOrigin != "https://input.test" || !hits[0].Details.CORSCredentialsSent {
		t.Fatal("CORS response policy changes not detected")
	}
	r.RespHeaders["X-Powered-By"] = []string{"PHP/8.3"}
	if len(d.Detect(ex, r, b, c)) != 3 {
		t.Fatal("new software disclosure missing")
	}
}

func TestDiffStructureDynamicFieldsAndBounds(t *testing.T) {
	ex := makeExchange("GET", "/target")
	b := liveTestBaseline(`{"time":1,"items":[{"id":1}],"a/b":"x"}`)
	c := model.AnomalyConfig{DetectDiff: true, DiffIgnoreJSONPaths: []string{"/time"}}
	d := &DiffDetector{}
	r := makeResult(200, 10, nil, []byte(`{"items":[{"id":2},{"id":3}],"time":"now","a/b":"y"}`))
	if len(d.Detect(ex, r, b, c)) != 0 {
		t.Fatal("scalar/order/list noise")
	}
	arrayBaseline := liveTestBaseline(`[1,"text"]`)
	if len(d.Detect(ex, makeResult(200, 10, nil, []byte(`[2]`)), arrayBaseline, c)) != 0 {
		t.Fatal("shorter heterogeneous array changed the schema")
	}
	if len(d.Detect(ex, makeResult(200, 10, nil, []byte(`[2,true]`)), arrayBaseline, c)) != 1 {
		t.Fatal("new array element type missing")
	}
	r.RespBody = []byte(`{"time":"now","items":[{"id":"text"}],"a/b":"y","debug":true}`)
	hits := d.Detect(ex, r, b, c)
	if len(hits) != 2 {
		t.Fatalf("missing JSON rules: %+v", hits)
	}
	for _, bad := range []string{`{"x":1,"x":2}`, `{} {}`, strings.Repeat("[", 70) + "0" + strings.Repeat("]", 70)} {
		if _, ok := jsonShape([]byte(bad), nil); ok {
			t.Fatal("ambiguous/deep JSON accepted")
		}
	}
	r.RespBody = []byte("Traceback (most recent call last):\n line 123")
	if len(d.Detect(ex, r, b, c)) != 1 {
		t.Fatal("stack disclosure missing")
	}
	b.Controls[1].RespBody = r.RespBody
	if len(d.Detect(ex, r, b, c)) != 0 {
		t.Fatal("baseline stack trace flagged")
	}
}

func TestConnectionTypedKindsAndProvenance(t *testing.T) {
	d := &ConnectionResetDetector{}
	ex := makeExchange("GET", "/target")
	c := model.AnomalyConfig{DetectConnectionResets: true}
	for _, test := range []struct {
		err  error
		kind string
	}{{fmt.Errorf("wrapped: %w", syscall.ECONNRESET), "reset"}, {io.EOF, "eof"}, {io.ErrUnexpectedEOF, "unexpected_eof"}, {syscall.ECONNREFUSED, ""}, {context.DeadlineExceeded, ""}, {errors.New("connection reset by peer"), ""}, {&net.OpError{Op: "dial", Err: syscall.ECONNRESET}, ""}} {
		r := makeResult(0, 10, test.err, nil)
		hits := d.Detect(ex, r, nil, c)
		if (len(hits) > 0) != (test.kind != "") {
			t.Fatalf("classification %v: %+v", test.err, hits)
		}
		if len(hits) > 0 && hits[0].Details.ConnectionErrorKind != test.kind {
			t.Fatal("wrong kind")
		}
		r.RequestSent = false
		if len(d.Detect(ex, r, nil, c)) != 0 {
			t.Fatal("unsent failure accepted")
		}
		r.RequestSent = true
		r.ContextErr = context.Canceled
		if len(d.Detect(ex, r, nil, c)) != 0 {
			t.Fatal("cancelled failure accepted")
		}
	}
}

func TestRedirectDestinationIsActualChangedInput(t *testing.T) {
	ex := makeExchange("GET", "/target")
	ex.Request.Query = "next=https%3A%2F%2Fevil.test%2Fpath"
	b := liveTestBaseline("")
	r := makeResult(302, 10, nil, nil)
	c := model.AnomalyConfig{DetectRedirects: true}
	d := &RedirectDetector{}
	for _, test := range []struct {
		location string
		hit      bool
	}{{"https://evil.test/path", true}, {"//evil.test/path", true}, {"/local", false}, {"https://target.test/next", false}, {"https://evil.test.target.test/", false}, {"https://other.test/?q=https://evil.test/path", false}, {"javascript:alert(1)", false}, {"https://evil.test@target.test/", false}} {
		r.RespHeaders = http.Header{"Location": {test.location}}
		if (len(d.Detect(ex, r, b, c)) > 0) != test.hit {
			t.Fatalf("Location %s", test.location)
		}
	}
	r.RespHeaders = http.Header{"Location": {"https://evil.test/path"}}
	b.Controls[0].StatusCode = 302
	b.Controls[0].RespHeaders = http.Header{"Location": {"https://evil.test/other"}}
	if len(d.Detect(ex, r, b, c)) != 0 {
		t.Fatal("existing external redirect flagged")
	}
}

func TestReflectionNovelInputContextAndMarker(t *testing.T) {
	ex := makeExchange("GET", "/target")
	ex.Request.Query = "q=ffuuzz_marker_123"
	b := liveTestBaseline("")
	r := makeResult(200, 10, nil, []byte("prefix ffuuzz_marker_123 suffix"))
	c := model.AnomalyConfig{DetectReflections: true}
	d := &ReflectionDetector{}
	hits := d.Detect(ex, r, b, c)
	if len(hits) != 1 || hits[0].Details.ReflectionOffset != 7 || !strings.Contains(hits[0].Details.ReflectionContext, "prefix") {
		t.Fatal("reflection context missing")
	}
	c.ReflectionMarker = "other_marker"
	if len(d.Detect(ex, r, b, c)) != 0 {
		t.Fatal("wrong marker accepted")
	}
	c.ReflectionMarker = "ffuuzz_marker_123"
	b.Controls[2].RespBody = r.RespBody
	if len(d.Detect(ex, r, b, c)) != 0 {
		t.Fatal("baseline reflection flagged")
	}
	b = liveTestBaseline("")
	ex.Request.Query = "q=original"
	r.RespBody = []byte("original")
	if len(d.Detect(ex, r, b, c)) != 0 {
		t.Fatal("unchanged input flagged")
	}
	ex.Request.Query = ""
	ex.Request.Headers = http.Header{"Content-Type": {"application/json"}}
	ex.Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte(`{"nested":{"value":"ffuuzz_marker_123"}}`))
	r.RespBody = []byte("ffuuzz_marker_123")
	if len(d.Detect(ex, r, b, c)) != 1 {
		t.Fatal("nested body reflection missing")
	}
}

func TestFormalRegistrationAndIncompleteResponses(t *testing.T) {
	c := model.AnomalyConfig{Detect5xx: true, LatencyMultiplier: 3, RegexPatterns: []string{"error"}, DetectStatusCodeChanges: true, DetectResponseSize: true, DetectHeaderChanges: true, DetectDiff: true, DetectConnectionResets: true, DetectRedirects: true, DetectReflections: true}
	d := NewMultiDetector(c, zerolog.Nop())
	if len(d.detectors) != 11 {
		t.Fatal("missing registration")
	}
	b := liveTestBaseline("")
	ex := makeExchange("GET", "/target")
	r := makeResult(403, 1000, nil, []byte("error"))
	r.BodyTruncated = true
	if len(d.Detect(ex, r, b, c)) != 0 {
		t.Fatal("partial response accepted")
	}
	for _, change := range []func(*replayer.ExchangeResult){func(r *replayer.ExchangeResult) { r.ContextErr = context.Canceled }, func(r *replayer.ExchangeResult) { r.RequestSent = false }} {
		r = makeResult(403, 1000, nil, []byte("error"))
		change(&r)
		if len(d.Detect(ex, r, b, c)) != 0 {
			t.Fatal("invalid provenance accepted")
		}
	}
	controls := b.Controls
	controls[1].BodyTruncated = true
	if LiveBaseline(controls, b.OriginalRequest, b.TargetURL) != nil {
		t.Fatal("partial baseline accepted")
	}
}

func TestReflectionEscapingAndOriginalMarker(t *testing.T) {
	marker := `<probe-"unique">&`
	ex := makeExchange("GET", "/target")
	ex.Request.Headers = http.Header{"X-Probe": {marker}}
	b := liveTestBaseline("")
	c := model.AnomalyConfig{DetectReflections: true, ReflectionMarker: marker}
	d := &ReflectionDetector{}
	for _, kind := range []string{"html", "json"} {
		r := makeResult(200, 10, nil, nil)
		r.RespHeaders = http.Header{"Content-Type": {"text/" + kind}}
		if kind == "html" {
			r.RespBody = []byte("prefix " + html.EscapeString(marker) + " suffix")
		} else {
			r.RespHeaders.Set("Content-Type", "application/json")
			encoded, _ := json.Marshal(marker)
			r.RespBody = encoded
		}
		hits := d.Detect(ex, r, b, c)
		if len(hits) != 1 || hits[0].Details.ReflectionEncoding != kind+"_escaped" {
			t.Fatalf("escaped %s reflection: %+v", kind, hits)
		}
		b.OriginalRequest.Headers = http.Header{"X-Probe": {marker + "-original"}}
		if len(d.Detect(ex, r, b, c)) != 0 {
			t.Fatal("marker already existed in original input")
		}
		b.OriginalRequest.Headers = nil
	}
}
