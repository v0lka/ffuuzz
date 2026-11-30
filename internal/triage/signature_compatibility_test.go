package triage

import (
	"encoding/base64"
	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"strings"
	"testing"
)

// Golden values were captured before the lazy-hash optimization. Stored signatures
// must remain compatible for both individual and sequence findings.
func TestSignatureStoredFormatCompatibility(t *testing.T) {
	exchange := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/items/42", Query: "q=test", Headers: map[string][]string{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"b":2,"a":1}`))}}
	control := model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "POST", Path: "/login"}}, exchange}}
	for _, sequence := range []bool{false, true} {
		for _, typ := range []model.FindingType{model.FindingServerError, model.FindingTimeout, model.FindingLatencyRegression, model.FindingRegexMatch, model.FindingStatusCodeChange, model.FindingResponseSize, model.FindingHeaderChange, model.FindingResponseDiff, model.FindingConnectionError, model.FindingOpenRedirect, model.FindingReflection, model.FindingIsolationForest, model.FindingEmbedding, "LEGACY"} {
			hit := anomaly.AnomalyHit{Type: typ, Method: "POST", Endpoint: "/items/42", Exchange: exchange, HitExchangeIndex: 1, ControlSession: &control, Details: model.FindingDetails{HTTPStatus: 500, RuleID: "rule-v1", TimeoutPhase: model.PhaseResponseHeaders, TimeoutMs: 200}}
			if sequence {
				hit.SequenceCriterion = &model.SequenceCriterion{Operator: "replay_cleanup", Producer: 0, Consumer: 1, Order: []int{0, 1, 1}, ControlIndex: 1}
			}
			suffix := "4f120f1bc265d883|rule-v1"
			switch typ {
			case model.FindingServerError:
				suffix = "4f120f1bc265d883"
			case model.FindingTimeout:
				suffix = "9f5fc3bc5ae5add4"
			case "LEGACY":
				suffix = "43258cff783fe703"
			}
			if sequence {
				suffix += "|sequence:v1|f71c31ed5029982e"
			}
			want := string(typ) + "|POST|/items/{id}|500|" + suffix
			if got := NewTriager().Signature(hit); got != want {
				t.Fatalf("sequence=%t type=%s: got %q, want %q", sequence, typ, got, want)
			}
		}
	}
}

// Large request bodies exercise the production path without a redundant JSON decode.
func BenchmarkSignatureStructuredInput(b *testing.B) {
	hit := anomaly.AnomalyHit{Type: model.FindingServerError, Exchange: model.Exchange{Request: model.RequestData{BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"value":"` + strings.Repeat("x", 256<<10) + `"}`))}}}
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		NewTriager().Signature(hit)
	}
}
