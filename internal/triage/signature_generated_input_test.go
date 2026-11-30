package triage

import (
	"encoding/base64"
	"encoding/json"
	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"strings"
	"testing"
)

// Fresh replay bindings do not create new findings for an unchanged generated probe.
func TestSignatureUsesGeneratedInputAndPreservesAuthContext(t *testing.T) {
	generated := model.RequestData{Method: "POST", Path: "/target", Headers: map[string][]string{"Authorization": {"Bearer {{token}}"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"csrf":"{{csrf}}","value":"probe"}`))}
	prefix := []model.Exchange{{RequestID: "ephemeral-one", Request: model.RequestData{Method: "POST", Path: "/login", BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"user":"alice"}`))}}}
	for _, kind := range []model.FindingType{model.FindingServerError, model.FindingTimeout, model.FindingStatusCodeChange, model.FindingRegexMatch} {
		t.Run(string(kind), func(t *testing.T) {
			first := anomaly.AnomalyHit{Type: kind, Method: "POST", Endpoint: "/target", HitExchangeIndex: 1, RequestBeforeReplay: &generated, SignaturePrefix: prefix, Details: model.FindingDetails{HTTPStatus: 500, RuleID: "rule-v1", TimeoutMs: 100, TimeoutPhase: model.PhaseResponseHeaders}}
			first.Exchange = model.CloneExchange(model.Exchange{Request: generated})
			first.Exchange.Request.Headers["Authorization"] = []string{"Bearer fresh-one"}
			first.Exchange.Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte(`{"csrf":"fresh-one","value":"probe"}`))
			second := first
			second.Exchange = model.CloneExchange(first.Exchange)
			second.Exchange.Request.Headers["Authorization"] = []string{"Bearer fresh-two"}
			second.Exchange.Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte(`{"csrf":"fresh-two","value":"probe"}`))
			triager := NewTriager()
			if triager.Signature(first) != triager.Signature(second) {
				t.Fatal("fresh values changed stable probe identity")
			}
			changed := second
			other := generated
			other.BodyB64 = base64.StdEncoding.EncodeToString([]byte(`{"csrf":"{{csrf}}","value":"other-probe"}`))
			changed.RequestBeforeReplay = &other
			if triager.Signature(first) == triager.Signature(changed) {
				t.Fatal("different generated mutations collapsed")
			}
			changed = second
			changed.SignaturePrefix = append([]model.Exchange(nil), prefix...)
			changed.SignaturePrefix[0] = model.CloneExchange(prefix[0])
			changed.SignaturePrefix[0].Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte(`{"user":"bob"}`))
			if triager.Signature(first) == triager.Signature(changed) {
				t.Fatal("different authentication preparation collapsed")
			}
			changed = second
			changed.SignaturePrefix = append([]model.Exchange(nil), prefix...)
			changed.SignaturePrefix[0].RequestID = "ephemeral-two"
			changed.SignaturePrefix[0].Response = model.ResponseData{BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"csrf":"fresh-two"}`))}
			if triager.Signature(first) != triager.Signature(changed) {
				t.Fatal("ephemeral metadata changed context identity")
			}
			if first.Exchange.Request.Headers["Authorization"][0] != "Bearer fresh-one" || first.Exchange.Request.BodyB64 == generated.BodyB64 {
				t.Fatal("signature changed actual evidence")
			}
		})
	}
}

// The new context is private and does not alter legacy single-request/sequence signatures.
func TestSignatureGeneratedContextCompatibilityAndPrivacy(t *testing.T) {
	generated := model.RequestData{Method: "POST", Path: "/target", BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"value":"probe"}`))}
	hit := anomaly.AnomalyHit{Type: model.FindingServerError, Method: "POST", Endpoint: "/target", Exchange: model.Exchange{Request: generated}, Details: model.FindingDetails{HTTPStatus: 500}}
	legacy := NewTriager().Signature(hit)
	hit.RequestBeforeReplay = &generated
	if NewTriager().Signature(hit) != legacy {
		t.Fatal("unchanged single-request format changed")
	}
	hit.SequenceCriterion = &model.SequenceCriterion{Operator: "replay_cleanup", ControlIndex: 0, Order: []int{0}}
	hit.ControlSession = &model.RecordingSession{Entries: []model.Exchange{{Request: generated}}}
	before := NewTriager().Signature(hit)
	other := model.RequestData{BodyB64: "PRIVATE_GENERATED"}
	hit.RequestBeforeReplay = &other
	hit.SignaturePrefix = []model.Exchange{{Request: model.RequestData{BodyB64: "PRIVATE_PREFIX"}}}
	if NewTriager().Signature(hit) != before {
		t.Fatal("generated context changed sequence signature")
	}
	raw, err := json.Marshal(hit)
	if err != nil || strings.Contains(string(raw), "PRIVATE_") {
		t.Fatal("private signature input serialized", err)
	}
}
