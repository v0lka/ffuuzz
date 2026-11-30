package engine

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/rs/zerolog"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
)

type capturingHitHandler struct {
	hit     anomaly.AnomalyHit
	session model.RecordingSession
	seed    int64
	path    string
	ops     []string
	calls   int
	err     error
}

func (h *capturingHitHandler) handleHit(_ context.Context, hit anomaly.AnomalyHit, session model.RecordingSession, _ []model.ExchangeResult, path string, seed int64, ops []string) error {
	h.hit, h.session, h.path, h.seed, h.ops = hit, session, path, seed, ops
	h.calls++
	return h.err
}

// Detection preserves original attribution and the clean control without any publication stores.
func TestCaseVerifierEmitsAttributedHitThroughPort(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "accepted", true: "rejected"}[fail], func(t *testing.T) {
			original := []model.Exchange{
				{RequestID: "setup", Request: model.RequestData{Method: "POST", Path: "/login"}},
				{RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/items/7"}},
			}
			mutated := append([]model.Exchange(nil), original...)
			mutated[1].Request.Method, mutated[1].Request.Path = "DELETE", "/mutated"
			trace := &model.MutationTrace{Version: 1}
			candidate := &preparedCase{task: SeedTask{MutationSeed: 42},
				session: model.RecordingSession{ID: "seed", Entries: mutated}, originals: original,
				operators: [][]string{nil, {"uri:test"}}, sequenceOps: []string{"seq:test"}, trace: trace}
			observed := caseObservation{results: []model.ExchangeResult{
				{Exchange: mutated[0], RequestSent: true, StatusCode: 200},
				{Exchange: mutated[1], RequestSent: true, StatusCode: 500},
			}}
			handler := &capturingHitHandler{}
			if fail {
				handler.err = errors.New("publication unavailable")
			}
			verifier := caseVerifier{detector: &anomaly.ServerErrorDetector{},
				anomalyCfg: model.AnomalyConfig{Detect5xx: true}, hits: handler, logger: zerolog.Nop()}
			if ok := verifier.inspectCase(context.Background(), candidate, observed); ok == fail {
				t.Fatal("hit acceptance was not propagated")
			}
			if handler.calls != 1 || handler.seed != 42 || handler.path != "/items/{_}" ||
				handler.hit.Method != "GET" || handler.hit.Endpoint != "/items/7" || handler.hit.HitExchangeIndex != 1 ||
				handler.hit.MutationTrace != trace || !reflect.DeepEqual(handler.ops, []string{"seq:test", "uri:test"}) {
				t.Fatalf("hit attribution changed: %+v", handler)
			}
			if handler.hit.ControlSession == nil || !reflect.DeepEqual(handler.hit.ControlSession.Entries, original) ||
				!reflect.DeepEqual(handler.session.Entries, mutated) {
				t.Fatal("verification lost the clean control or changed candidate inputs")
			}
		})
	}
}

// The verifier passes immutable generated identity separately from actual wire evidence.
func TestCaseVerifierPreservesGeneratedSignatureInput(t *testing.T) {
	for _, snapshot := range []bool{false, true} {
		t.Run(map[bool]string{false: "fallback", true: "replayer_snapshot"}[snapshot], func(t *testing.T) {
			generated := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/target", Query: "token={{token}}&probe=one"}}
			setup := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/login"}}
			candidate := &preparedCase{session: model.RecordingSession{Entries: []model.Exchange{setup, generated}}, originals: []model.Exchange{setup, generated}, operators: [][]string{nil, {"param:string_mutation"}}}
			actual := model.CloneExchange(generated)
			actual.Request.Query = "token=fresh&probe=one"
			result := model.ExchangeResult{Exchange: actual, StatusCode: 500, RequestSent: true}
			if snapshot {
				before := generated.Request
				result.RequestBeforeReplay = &before
			}
			handler := &capturingHitHandler{}
			rules := []model.ResponseExtractionRule{{Name: "token", Source: "header", Header: "X-Role", Regex: "(.+)"}}
			verifier := caseVerifier{detector: &anomaly.ServerErrorDetector{}, anomalyCfg: model.AnomalyConfig{Detect5xx: true}, hits: handler, extractionRules: rules, logger: zerolog.Nop()}
			if !verifier.inspectExchange(context.Background(), candidate, caseObservation{results: []model.ExchangeResult{{Exchange: setup}, result}}, 1, result) {
				t.Fatal("hit rejected")
			}
			if handler.calls != 1 || handler.hit.RequestBeforeReplay == nil || !reflect.DeepEqual(*handler.hit.RequestBeforeReplay, generated.Request) || !reflect.DeepEqual(handler.hit.SignaturePrefix, []model.Exchange{setup}) || handler.hit.Exchange.Request.Query != "token=fresh&probe=one" {
				t.Fatal("generated identity or actual evidence lost")
			}
			if !reflect.DeepEqual(handler.hit.SignatureExtractionRules, rules) {
				t.Fatal("deduplication lost the extraction policy")
			}
		})
	}
}
