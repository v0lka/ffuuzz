package triage

import (
	"context"
	"encoding/base64"
	"github.com/rs/zerolog"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
)

type mockReplayer struct {
	replayFn func(ctx context.Context, session model.RecordingSession, baseURL string, wctx *replayer.WorkerContext, rules []replayer.ExtractionRule) ([]replayer.ExchangeResult, error)
}

func (m *mockReplayer) ReplayIsolatedSession(ctx context.Context, session model.RecordingSession, baseURL string, budget time.Duration, rules []model.ResponseExtractionRule) ([]replayer.ExchangeResult, error) {
	return m.replayFn(ctx, session, baseURL, replayer.NewWorkerContext(budget, zerolog.Nop()), rules)
}

func TestNormalizePath_NumericIDs(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"/api/users/123", "/api/users/{id}"},
		{"/api/users/123/posts/456", "/api/users/{id}/posts/{id}"},
		{"/api/users/0", "/api/users/{id}"},
		{"/api/users/999999999", "/api/users/{id}"},
		{"/api/users", "/api/users"},
	}
	for _, tt := range tests {
		got := NormalizePath(tt.input)
		if got != tt.want {
			t.Errorf("NormalizePath(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestNormalizePath_UUIDs(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"/api/users/550e8400-e29b-41d4-a716-446655440000", "/api/users/{uuid}"},
		{"/api/users/550e8400-e29b-41d4-a716-446655440000/posts", "/api/users/{uuid}/posts"},
		{"/api/a/550e8400-E29B-41d4-a716-446655440000/b", "/api/a/{uuid}/b"},
	}
	for _, tt := range tests {
		got := NormalizePath(tt.input)
		if got != tt.want {
			t.Errorf("NormalizePath(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestNormalizePath_Mixed(t *testing.T) {
	input := "/api/users/550e8400-e29b-41d4-a716-446655440000/posts/42"
	got := NormalizePath(input)
	want := "/api/users/{uuid}/posts/{id}"
	if got != want {
		t.Errorf("NormalizePath(%q) = %q, want %q", input, got, want)
	}
}

func TestNormalizePath_NoChange(t *testing.T) {
	tests := []string{
		"/api/users",
		"/healthz",
		"/",
		"",
	}
	for _, input := range tests {
		got := NormalizePath(input)
		if got != input {
			t.Errorf("NormalizePath(%q) = %q, want unchanged", input, got)
		}
	}
}

func TestNormalizePath_FuzzSegments(t *testing.T) {
	longSeg := strings.Repeat("A", 1024)
	tests := []struct {
		input string
		want  string
	}{
		// Long segment appended by uri:long_value mutation
		{"/rest/admin/application-version/" + longSeg, "/rest/admin/application-version/{fuzz}"},
		// Different lengths should map to the same signature
		{"/api/items/" + strings.Repeat("A", 64), "/api/items/{fuzz}"},
		{"/api/items/" + strings.Repeat("A", 4096), "/api/items/{fuzz}"},
		// Short segments are untouched
		{"/api/items/shorttoken", "/api/items/shorttoken"},
		// Exactly at threshold
		{"/x/" + strings.Repeat("B", 64), "/x/{fuzz}"},
		// Just below threshold
		{"/x/" + strings.Repeat("B", 63), "/x/" + strings.Repeat("B", 63)},
	}
	for _, tt := range tests {
		got := NormalizePath(tt.input)
		if got != tt.want {
			preview := tt.input
			if len(preview) > 60 {
				preview = preview[:60] + "..."
			}
			t.Errorf("NormalizePath(%q) = %q, want %q", preview, got, tt.want)
		}
	}
}

func TestSignature_DeduplicatesLongFuzzPaths(t *testing.T) {
	triager := NewTriager()
	base := anomaly.AnomalyHit{
		Type:   model.FindingServerError,
		Method: "GET",
		Exchange: model.Exchange{
			Request: model.RequestData{BodyB64: ""},
		},
	}

	// Different fuzz payload lengths on the same endpoint must produce the same signature.
	hit1 := base
	hit1.Endpoint = "/rest/admin/application-version/" + strings.Repeat("A", 1024)
	hit2 := base
	hit2.Endpoint = "/rest/admin/application-version/" + strings.Repeat("A", 4096)
	hit3 := base
	hit3.Endpoint = "/rest/admin/application-version/" + strings.Repeat("A", 65536)

	s1 := triager.Signature(hit1)
	s2 := triager.Signature(hit2)
	s3 := triager.Signature(hit3)

	if s1 != s2 || s2 != s3 {
		t.Errorf("fuzz paths of different lengths should deduplicate to same signature:\n  s1=%q\n  s2=%q\n  s3=%q", s1, s2, s3)
	}
}

func TestHashPayload_Empty(t *testing.T) {
	got := HashPayload("")
	if got != "empty" {
		t.Errorf("HashPayload(\"\") = %q, want %q", got, "empty")
	}
}

func TestHashPayload_Deterministic(t *testing.T) {
	body := "eyJuYW1lIjoiSm9obiJ9" // base64 of {"name":"John"}
	h1 := HashPayload(body)
	h2 := HashPayload(body)
	if h1 != h2 {
		t.Errorf("HashPayload not deterministic: %q != %q", h1, h2)
	}
	if len(h1) != 16 {
		t.Errorf("HashPayload length = %d, want 16 hex chars", len(h1))
	}
}

func TestHashPayload_DifferentBodies(t *testing.T) {
	h1 := HashPayload("aGVsbG8=") // "hello"
	h2 := HashPayload("d29ybGQ=") // "world"
	if h1 == h2 {
		t.Error("HashPayload should differ for different bodies")
	}
}

func TestSignature_Format(t *testing.T) {
	triager := NewTriager()
	hit := anomaly.AnomalyHit{
		Type:     "timeout",
		Method:   "POST",
		Endpoint: "/api/users/123",
		Exchange: model.Exchange{
			Request: model.RequestData{
				BodyB64: "dGVzdA==",
			},
		},
	}
	hit.Details.HTTPStatus = 500

	sig := triager.Signature(hit)

	// Format: TYPE|METHOD|normalizedPath|statusCode|hash
	parts := splitSignature(sig)
	if len(parts) != 5 {
		t.Fatalf("Signature has %d parts, want 5: %q", len(parts), sig)
	}
	if parts[0] != "timeout" {
		t.Errorf("Signature type = %q, want %q", parts[0], "timeout")
	}
	if parts[1] != "POST" {
		t.Errorf("Signature method = %q, want %q", parts[1], "POST")
	}
	if parts[2] != "/api/users/{id}" {
		t.Errorf("Signature path = %q, want %q", parts[2], "/api/users/{id}")
	}
	if parts[3] != "500" {
		t.Errorf("Signature status = %q, want %q", parts[3], "500")
	}
	if len(parts[4]) != 16 {
		t.Errorf("Signature hash length = %d, want 16", len(parts[4]))
	}
}

func TestSignature_SameHitSameSignature(t *testing.T) {
	triager := NewTriager()
	hit := anomaly.AnomalyHit{
		Type:     "server_error",
		Method:   "GET",
		Endpoint: "/api/items/42",
		Exchange: model.Exchange{
			Request: model.RequestData{
				BodyB64: "",
			},
		},
	}
	s1 := triager.Signature(hit)
	s2 := triager.Signature(hit)
	if s1 != s2 {
		t.Errorf("Same hit produced different signatures: %q vs %q", s1, s2)
	}
}

func TestSignature_DifferentTypesAreDifferent(t *testing.T) {
	triager := NewTriager()
	base := anomaly.AnomalyHit{
		Method:   "GET",
		Endpoint: "/api/test",
		Exchange: model.Exchange{
			Request: model.RequestData{BodyB64: "dGVzdA=="},
		},
	}

	hit1 := base
	hit1.Type = "timeout"
	hit2 := base
	hit2.Type = "server_error"

	if triager.Signature(hit1) == triager.Signature(hit2) {
		t.Error("Different anomaly types should produce different signatures")
	}
}

func TestSignature_NormalizesIDs(t *testing.T) {
	triager := NewTriager()
	hit1 := anomaly.AnomalyHit{
		Type:     "timeout",
		Method:   "GET",
		Endpoint: "/api/users/100",
		Exchange: model.Exchange{
			Request: model.RequestData{BodyB64: ""},
		},
	}
	hit2 := anomaly.AnomalyHit{
		Type:     "timeout",
		Method:   "GET",
		Endpoint: "/api/users/200",
		Exchange: model.Exchange{
			Request: model.RequestData{BodyB64: ""},
		},
	}

	s1 := triager.Signature(hit1)
	s2 := triager.Signature(hit2)
	if s1 != s2 {
		t.Errorf("IDs should be normalized to same signature: %q vs %q", s1, s2)
	}
}

func TestSignature_DifferentStatusCodes(t *testing.T) {
	triager := NewTriager()
	base := anomaly.AnomalyHit{
		Type:     "server_error",
		Method:   "GET",
		Endpoint: "/api/test",
		Exchange: model.Exchange{
			Request: model.RequestData{BodyB64: "dGVzdA=="},
		},
	}
	hit500 := base
	hit500.Details.HTTPStatus = 500
	hit502 := base
	hit502.Details.HTTPStatus = 502
	hit200 := base
	hit200.Details.HTTPStatus = 200

	s500 := triager.Signature(hit500)
	s502 := triager.Signature(hit502)
	s200 := triager.Signature(hit200)

	if s500 == s502 {
		t.Errorf("different HTTP status codes (500 vs 502) should produce different signatures")
	}
	if s500 == s200 {
		t.Errorf("different HTTP status codes (500 vs 200) should produce different signatures")
	}
}

func splitSignature(sig string) []string {
	var parts []string
	current := ""
	for _, c := range sig {
		if c == '|' {
			parts = append(parts, current)
			current = ""
		} else {
			current += string(c)
		}
	}
	parts = append(parts, current)
	return parts
}

func TestHashPayload_JSONBody(t *testing.T) {
	// JSON with same values but different key order should produce same hash
	body1 := base64.StdEncoding.EncodeToString([]byte(`{"a":1,"b":2}`))
	body2 := base64.StdEncoding.EncodeToString([]byte(`{"b":2,"a":1}`))
	h1 := HashPayload(body1)
	h2 := HashPayload(body2)
	if h1 != h2 {
		t.Errorf("JSON with same keys in different order should produce same hash: %q != %q", h1, h2)
	}
}

func TestHashPayload_DifferentJSONValues(t *testing.T) {
	// JSON with same keys but different values MUST produce different hashes.
	// Regression: the old normalizeJSON replaced values with type names,
	// causing completely different attacks (SQLi vs SSTI vs XSS) on the same
	// endpoint to be incorrectly deduplicated.
	body1 := base64.StdEncoding.EncodeToString([]byte(`{"a":1,"b":2}`))
	body2 := base64.StdEncoding.EncodeToString([]byte(`{"a":999,"b":2}`))
	h1 := HashPayload(body1)
	h2 := HashPayload(body2)
	if h1 == h2 {
		t.Errorf("JSON with different values should produce different hashes: %q", h1)
	}
}

func TestHashPayload_NestedJSON(t *testing.T) {
	// Nested JSON objects should have keys sorted recursively
	body1 := base64.StdEncoding.EncodeToString([]byte(`{"outer":{"b":2,"a":1}}`))
	body2 := base64.StdEncoding.EncodeToString([]byte(`{"outer":{"a":1,"b":2}}`))
	h1 := HashPayload(body1)
	h2 := HashPayload(body2)
	if h1 != h2 {
		t.Errorf("Nested JSON with same values in different key order should produce same hash: %q != %q", h1, h2)
	}
}

func TestHashPayload_NonJSON(t *testing.T) {
	h := HashPayload("not json at all")
	if h == "empty" {
		t.Error("non-JSON non-empty body should not return 'empty'")
	}
	if len(h) != 16 {
		t.Errorf("hash length = %d, want 16", len(h))
	}
}

func TestHashPayloadPreservesLargeNumbers(t *testing.T) {
	hash := func(s string) string { return HashPayload(base64.StdEncoding.EncodeToString([]byte(s))) }
	if hash(`{"n":9007199254740992}`) == hash(`{"n":9007199254740993}`) {
		t.Fatal("distinct integers collapsed")
	}
	if hash(`{"n":1} {"n":2}`) == hash(`{"n":1}`) {
		t.Fatal("trailing document discarded")
	}
	if hash(`{"b":2,"a":1}`) != hash(`{"a":1,"b":2}`) {
		t.Fatal("object ordering changed signature")
	}
}
