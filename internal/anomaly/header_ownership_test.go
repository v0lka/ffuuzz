package anomaly

import (
	"net/http"
	"strings"
	"testing"
	"time"
	"unsafe"

	"ffuuzz/internal/model"
)

// Display bounds must not shorten criterion identity or retain the full leased header.
func TestHeaderEvidenceOwnsBoundedValuesWithoutChangingCriterion(t *testing.T) {
	prefix := strings.Repeat("x", 128<<10)
	original, candidate := prefix+"original", prefix+"candidate"
	controls := make([]model.ExchangeResult, 3)
	for i := range controls {
		controls[i] = model.ExchangeResult{RequestSent: true, StatusCode: 200, RespHeaders: http.Header{"Content-Security-Policy": {original}}}
	}
	request := model.RequestData{Method: "GET", Path: "/target"}
	baseline := LiveBaseline(controls, request, "http://target.test")
	result := model.ExchangeResult{RequestSent: true, StatusCode: 200, RespHeaders: http.Header{"Content-Security-Policy": {candidate}}}
	hits := (&HeaderChangeDetector{}).Detect(model.Exchange{Request: request}, result, baseline, model.AnomalyConfig{DetectHeaderChanges: true})
	if len(hits) != 1 || len(hits[0].Details.ObservedHeaderValue) != 2048 || hits[0].Details.RuleID != "header:content-security-policy:changed:"+ruleID("value", candidate) {
		t.Fatal("large accepted header lost its full comparison criterion", hits)
	}
	if unsafe.StringData(hits[0].Details.BaselineHeaderValue) == unsafe.StringData(original) || unsafe.StringData(hits[0].Details.ObservedHeaderValue) == unsafe.StringData(candidate) {
		t.Fatal("bounded evidence pins leased header storage")
	}
	scope := BaselineScope{Session: model.RecordingSession{Entries: []model.Exchange{{Request: request}}}, ExchangeIndex: 0, TargetURL: "http://target.test", TimeoutMs: 1000}
	snapshot, err := BuildBaselineSnapshot("campaign", scope, baseline, time.Now(), time.Minute)
	if err != nil || len(snapshot.Headers["Content-Security-Policy"][0]) != 2048 || unsafe.StringData(snapshot.Headers["Content-Security-Policy"][0]) == unsafe.StringData(original) {
		t.Fatal("baseline metadata pins leased header storage", err)
	}
}
