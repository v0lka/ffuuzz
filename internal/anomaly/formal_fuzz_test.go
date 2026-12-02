package anomaly

import (
	"encoding/json"
	"net/http"
	"testing"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

func FuzzFormalResponseAnalysis(f *testing.F) {
	for _, seed := range []string{`{"id":1}`, `{"id":"changed","debug":true}`, `{"x":1,"x":2}`, "Traceback (most recent call last):", `ffuuzz_marker_123`, "fatal\x00error", "[[]]"} {
		f.Add([]byte(seed))
	}
	cfg := model.AnomalyConfig{LatencyMultiplier: 3, RegexPatterns: []string{"fatal", "error+", "(?s).+"}, DetectStatusCodeChanges: true, DetectResponseSize: true, DetectHeaderChanges: true, DetectDiff: true, DetectRedirects: true, DetectReflections: true}
	detector := NewMultiDetector(cfg, zerolog.Nop())
	f.Fuzz(func(t *testing.T, body []byte) {
		if len(body) > 64<<10 {
			t.Skip()
		}
		ex := makeExchange("GET", "/target")
		ex.Request.Query = "q=ffuuzz_marker_123"
		r := makeResult(403, 250, nil, body)
		r.RespHeaders = http.Header{"Content-Type": {"application/json"}}
		for _, hit := range detector.Detect(ex, r, liveTestBaseline(`{"id":1}`), cfg) {
			if _, err := json.Marshal(hit.Details); err != nil {
				t.Fatal("non-finite/unserializable evidence", err)
			}
			if len(hit.Details.MatchSnippet) > 256 || len(hit.Details.ReflectionContext) > 256 || hit.Details.RuleID == "" {
				t.Fatal("unbounded or missing rule evidence")
			}
		}
	})
}
