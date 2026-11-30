package triage

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestControlledReplayCaptureBoundAndPrivacy(t *testing.T) {
	r := replayer.ExchangeResult{RequestSent: true, StatusCode: 200, RespBody: []byte(`{"error":"SQLSTATE PRIVATE_SECRET","data":true}`), RespHeaders: http.Header{"Content-Type": {"application/json; charset=utf-8"}, "Set-Cookie": {"PRIVATE_COOKIE"}}}
	c := captureResponse(r)
	if c == nil || !c.Complete || c.Truncated || c.HeaderCount != 2 || c.ContentType != "json" {
		t.Fatalf("bad complete capture: %+v", c)
	}
	f := model.Finding{Type: model.FindingServerError, Details: model.FindingDetails{ServerErrorEvidence: &model.ServerErrorEvidence{Samples: []model.ServerErrorSample{{Role: "control_before", Outcome: "response", HTTPStatus: 200, Response: c}, {Role: "candidate", Outcome: "server_error", HTTPStatus: 500, Response: c}}}}}
	p := model.ArtifactPayload{Session: model.RecordingSession{Entries: []model.Exchange{{}}}}
	e := BuildFindingEvidence(&f, &p)
	if e.SchemaVersion != 3 || e.State != "ready" || e.Samples[0].Body.JSONShape == "" || !slices.Contains(e.Samples[0].Body.Diagnostics, "sqlstate") || slices.Contains(e.Limitations, "live_control_full_bodies_unavailable") {
		t.Fatalf("live context missing: %+v", e)
	}
	public, _ := json.Marshal(f)
	prepared, _ := json.Marshal(e)
	for _, b := range [][]byte{public, prepared} {
		if strings.Contains(string(b), c.BodyB64) || strings.Contains(string(b), "PRIVATE_") {
			t.Fatalf("private bytes escaped: %s", b)
		}
	}
	stored, _ := json.Marshal(f.Details)
	if !strings.Contains(string(stored), c.BodyB64) || f.Details.ServerErrorEvidence.Samples[0].Response.BodyB64 == "" {
		t.Fatal("read mutated private proof")
	}
	r.RespBody = []byte(strings.Repeat("x", maxReplayCaptureBytes+100))
	c = captureResponse(r)
	decoded, _ := base64.StdEncoding.DecodeString(c.BodyB64)
	if len(decoded) != maxReplayCaptureBytes || !c.Truncated || !c.Complete || c.ObservedBytes != len(r.RespBody) {
		t.Fatal("capture limit confused with incomplete response")
	}
	r.BodyTruncated = true
	c = captureResponse(r)
	if c.Complete || !c.Truncated {
		t.Fatal("incomplete response marked complete")
	}
	r.RequestSent = false
	if captureResponse(r) != nil {
		t.Fatal("unreached response captured")
	}
}

func TestEveryFormalReplayCapturesItsOwnResponse(t *testing.T) {
	c, result := formalTestCase(model.FindingResponseDiff)
	rep := &mockReplayer{replayFn: func(_ context.Context, s model.RecordingSession, _ string, _ *replayer.WorkerContext, _ []replayer.ExtractionRule) ([]replayer.ExchangeResult, error) {
		r := result(s.Entries[1], s.Entries[1].Request.Query != c.Control.Entries[1].Request.Query)
		return []replayer.ExchangeResult{{}, r}, nil
	}}
	ok, e, err := NewTriager().ConfirmFormal(context.Background(), c, rep, zerolog.Nop())
	if err != nil || !ok || len(e.Samples) != 9 {
		t.Fatal(ok, e, err)
	}
	for _, s := range e.Samples {
		if s.Response == nil || s.Response.BodyB64 == "" || !s.Response.Complete {
			t.Fatalf("sample lost capture: %+v", s)
		}
	}
}

func TestFeatureExtractionMissingCensoringAndCompleteBodySize(t *testing.T) {
	yes, no := true, false
	small, big, headers := 10, 10000, 2
	e := &model.FindingEvidence{SchemaVersion: 2, State: "ready", CandidateRequest: &model.EvidenceRequest{Method: "POST"}, Samples: []model.EvidenceSample{
		{Role: "control_before", Outcome: "response", Status: 200, DurationMs: 10, ObservedBytes: &small, ResponseComplete: &yes, HeaderCount: &headers},
		{Role: "candidate", Outcome: "response", Status: 500, DurationMs: 30, ObservedBytes: &big, ResponseComplete: &yes, Body: model.EvidenceBody{CapturedBytes: 8192, Truncated: true}},
		{Role: "control_after", Outcome: "response", Status: 200, DurationMs: 20, ObservedBytes: &small, ResponseComplete: &yes},
		{Role: "candidate", Outcome: "timeout", DurationMs: 1000, ObservedBytes: &big, ResponseComplete: &no},
	}}
	f := ExtractFeatures(e)
	if f.Values["control_latency_ms"] != float64(15) || f.Values["candidate_latency_ms"] != float64(30) || f.Values["body_bytes_ratio"] != float64(1000) || f.Values["timeout_samples"] != 1 {
		t.Fatalf("wrong features: %+v", f)
	}
	if !slices.Contains(f.Missing, "candidate_header_count") || f.Values["candidate_header_count"] != nil {
		t.Fatal("missing imputed as zero")
	}
	first, _ := json.Marshal(f)
	second, _ := json.Marshal(ExtractFeatures(e))
	if string(first) != string(second) {
		t.Fatal("features nondeterministic")
	}
	e.Samples = nil
	e.CandidateResponse = nil
	f = ExtractFeatures(e)
	if f.Values["candidate_latency_ms"] != nil {
		t.Fatal("absent latency invented")
	}
	e.CandidateResponse = &model.EvidenceResponse{Status: 200, DurationMs: 900, Body: model.EvidenceBody{CapturedBytes: 400, Truncated: false}}
	f = ExtractFeatures(e)
	if f.Values["candidate_latency_ms"] != nil || f.Values["candidate_body_bytes"] != nil || f.Values["initial_response_observed_ms"] != int64(900) {
		t.Fatal("legacy capture incorrectly proved completion", f)
	}
}
