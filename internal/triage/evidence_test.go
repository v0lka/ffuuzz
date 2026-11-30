package triage

import (
	"encoding/base64"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

func encodeEvidenceBody(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func TestFindingEvidenceSelectsOccurrenceBeforeRedaction(t *testing.T) {
	index := 12
	f := &model.Finding{Type: model.FindingServerError, Details: model.FindingDetails{ExchangeIndex: 0, BaselineStatus: 299,
		ServerErrorEvidence: &model.ServerErrorEvidence{Samples: []model.ServerErrorSample{
			{Run: 1, Role: "control_before", Outcome: "response", HTTPStatus: 201, ObservedMs: 3},
			{Run: 1, Role: "candidate", Outcome: "server_error", HTTPStatus: 500, ObservedMs: 9, ResponseSnippetB64: encodeEvidenceBody("SQLSTATE PRIVATE_TOKEN")},
			{Run: 1, Role: "control_after", Outcome: "response", HTTPStatus: 201, ObservedMs: 4},
		}}}}
	p := &model.ArtifactPayload{MatchedExchangeIndex: &index, Session: model.RecordingSession{Entries: make([]model.Exchange, 20)}, ServerErrorControlSession: &model.RecordingSession{Entries: make([]model.Exchange, 20)}}
	p.Session.Entries[0].Response = model.ResponseData{Status: 302, BodyB64: encodeEvidenceBody("panic: wrong login")}
	p.Session.Entries[index] = model.Exchange{Request: model.RequestData{Method: "POST", Path: "/users/PRIVATE_PATH", Query: "PRIVATE_KEY=PRIVATE_QUERY", Headers: map[string][]string{"Authorization": {"PRIVATE_AUTH"}, "PRIVATE_HEADER": {"PRIVATE_VALUE"}}, BodyB64: encodeEvidenceBody(`{"message":"PRIVATE_INPUT","PRIVATE_KEY":123,"data":true}`)}, Response: model.ResponseData{Status: 500, BodyB64: encodeEvidenceBody(`{"error":"SQL syntax PRIVATE_PASSWORD","password":"PRIVATE_SECRET"}`)}, DurationMs: 9}
	p.ServerErrorControlSession.Entries[index] = model.Exchange{Request: model.RequestData{Method: "GET"}, Response: model.ResponseData{Status: 202, BodyB64: encodeEvidenceBody("panic: stale seed")}}
	before, _ := json.Marshal([]any{f, p})
	e := BuildFindingEvidence(f, p)
	if e.State != "ready" || e.CandidateRequest.ExchangeIndex != index || e.CandidateResponse.Status != 500 || e.OriginalRequest.Method != "GET" {
		t.Fatalf("wrong selected evidence: %+v", e)
	}
	if !slices.Equal(e.CandidateResponse.Body.Diagnostics, []string{"sql syntax"}) || e.CandidateResponse.Body.JSONShape == "" || len(e.Samples) != 3 || e.Samples[0].Status != 201 {
		t.Fatalf("observations lost: %+v", e)
	}
	if !e.Samples[1].Body.Truncated || e.Samples[1].Body.JSONShape != "" || e.Samples[1].Source != "finding.details.server_error_evidence.samples[1]" {
		t.Fatalf("snippet/source misrepresented: %+v", e.Samples[1])
	}
	data, _ := json.Marshal(e)
	if strings.Contains(string(data), "PRIVATE_") || strings.Contains(string(data), "panic:") || strings.Contains(string(data), "stale seed") || strings.Contains(string(data), "299") {
		t.Fatal("private or unrelated data escaped", string(data))
	}
	after, _ := json.Marshal([]any{f, p})
	if string(before) != string(after) {
		t.Fatal("preparation mutated persisted input")
	}
}

func TestFindingEvidenceUsesSequenceControlMapping(t *testing.T) {
	f := &model.Finding{Type: model.FindingResponseDiff}
	p := &model.ArtifactPayload{SequenceCriterion: &model.SequenceCriterion{ControlIndex: 2}, Session: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "DELETE"}, Response: model.ResponseData{Status: 500}}}}, FormalControlSession: &model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET"}}, {}, {Request: model.RequestData{Method: "PATCH"}}}}}
	e := BuildFindingEvidence(f, p)
	if e.OriginalRequest == nil || e.OriginalRequest.ExchangeIndex != 2 || e.OriginalRequest.Method != "PATCH" || !strings.Contains(e.OriginalRequest.Source, "entries[2]") {
		t.Fatalf("wrong control occurrence: %+v", e.OriginalRequest)
	}
	if !slices.Contains(e.Limitations, "live_controls_missing") {
		t.Fatal("recorded control session must not count as live control")
	}
}

func TestFindingEvidenceMinimizationKeepsOriginalResponseSeparate(t *testing.T) {
	f := &model.Finding{Type: model.FindingServerError, Details: model.FindingDetails{ServerErrorEvidence: &model.ServerErrorEvidence{Samples: []model.ServerErrorSample{{Role: "candidate", Outcome: "server_error", HTTPStatus: 599}}}}}
	p := &model.ArtifactPayload{Session: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "POST"}}}}, Minimization: &model.MinimizationRecord{
		Info:                         &model.MinimizationInfo{Changed: true, KeptOriginalIndices: []int{2}, ServerErrorEvidence: &model.ServerErrorEvidence{Samples: []model.ServerErrorSample{{Role: "candidate", Outcome: "server_error", HTTPStatus: 503}, {Role: "control_before", Outcome: "response", HTTPStatus: 200}}}},
		OriginalMatchedExchangeIndex: 2, OriginalSession: model.RecordingSession{Entries: []model.Exchange{{}, {}, {Response: model.ResponseData{Status: 500, BodyB64: encodeEvidenceBody("SQL syntax")}}}},
	}}
	e := BuildFindingEvidence(f, p)
	if e.State != "ready" || e.CandidateResponse != nil || e.OriginalResponse == nil || e.OriginalResponse.Status != 500 || e.Samples[0].Status != 503 || e.Samples[0].Source != "artifact.minimization.info.server_error_evidence.samples[0]" {
		t.Fatalf("original/reduced observations confused: %+v", e)
	}
	p.Minimization.Info.KeptOriginalIndices = []int{1}
	if e = BuildFindingEvidence(f, p); e.OriginalResponse != nil {
		t.Fatal("invalid original occurrence mapping must not expose a response")
	}
	p.Minimization.Info.ServerErrorEvidence = nil
	p.Session.Entries[0].Response.Status = 500 // legacy stale response after reduction
	if e = BuildFindingEvidence(f, p); e.State != "insufficient_evidence" {
		t.Fatal("original finding proof must not stand in for reduced candidate observations")
	}
}

func TestFindingEvidenceMissingDataAndIdentity(t *testing.T) {
	f := &model.Finding{ID: "finding", CampaignID: "campaign", Details: model.FindingDetails{HTTPStatus: 500}}
	badIndex := 3
	for name, p := range map[string]*model.ArtifactPayload{
		"absent":         nil,
		"wrong finding":  {FindingID: "other"},
		"wrong campaign": {CampaignID: "other"},
		"wrong index":    {MatchedExchangeIndex: &badIndex, Session: model.RecordingSession{Entries: []model.Exchange{{Response: model.ResponseData{Status: 500}}}}},
		"metadata only":  {Session: model.RecordingSession{Entries: []model.Exchange{{}}}},
	} {
		t.Run(name, func(t *testing.T) {
			if e := BuildFindingEvidence(f, p); e.State != "insufficient_evidence" {
				t.Fatalf("metadata or another occurrence treated as evidence: %+v", e)
			}
		})
	}
}

func TestEvidenceBodyBoundsAndMissingStates(t *testing.T) {
	for _, tc := range []struct {
		name, body, state string
		truncated         bool
	}{
		{"missing", "", "missing", false},
		{"invalid", "!private", "invalid_base64", false},
		{"binary", base64.StdEncoding.EncodeToString([]byte{0, 255}), "binary_omitted", false},
		{"oversized", encodeEvidenceBody(strings.Repeat("a", maxEvidenceBodyBytes+1)), "size_limit", false},
		{"deep", encodeEvidenceBody(strings.Repeat("[", 15) + "1" + strings.Repeat("]", 15)), "shape_limit", false},
		{"wide", encodeEvidenceBody("[" + strings.Repeat("1,", 128) + "1]"), "shape_limit", false},
		{"partial", encodeEvidenceBody(`{"error":"PRIVATE_VALUE"}`), "values_omitted", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := evidenceBody(tc.body, tc.truncated)
			if b.State != tc.state || tc.truncated && !b.Truncated || b.JSONShape != "" {
				t.Fatalf("wrong omission/limit state: %+v", b)
			}
		})
	}
}
