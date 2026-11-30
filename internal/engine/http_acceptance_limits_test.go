package engine

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
)

// Baseline variability must not become a mutation-caused finding.
func TestHTTPDetectorAcceptanceBackgroundNoise(t *testing.T) {
	all := model.AnomalyConfig{
		Detect5xx: true, DetectStatusCodeChanges: true, DetectResponseSize: true,
		DetectHeaderChanges: true, DetectDiff: true, DetectConnectionResets: true,
		DetectRedirects: true, DetectReflections: true,
		LatencyMultiplier: 3, LatencyMinDeltaMs: 10000,
		RegexPatterns: []string{"baseline-note"}, ReflectionMarker: "ffuuzz_acceptance_marker",
	}
	for _, tc := range []struct {
		name string
		cfg  model.AnomalyConfig
	}{
		{"status_variability", model.AnomalyConfig{DetectStatusCodeChanges: true}},
		{"size_variability", model.AnomalyConfig{DetectResponseSize: true}},
		{"header_nonce_variability", model.AnomalyConfig{DetectHeaderChanges: true}},
		{"json_value_variability", model.AnomalyConfig{DetectDiff: true}},
		{"preexisting_error_text", model.AnomalyConfig{RegexPatterns: []string{"baseline-note"}}},
		{"preexisting_reflection", model.AnomalyConfig{DetectReflections: true, ReflectionMarker: "ffuuzz_acceptance_marker"}},
		{"unrelated_redirect", model.AnomalyConfig{DetectRedirects: true}},
		{"combined_noise", all},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests, probes atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := requests.Add(1)
				if r.Header.Get("X-Input") == "ffuuzz_acceptance_marker" {
					probes.Add(1)
				}
				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("Content-Security-Policy", fmt.Sprintf("script-src 'nonce-%d'", n))
				w.Header().Set("X-Debug-Token", fmt.Sprintf("dynamic-%d", n))
				status := 200 + int(n%3)
				if tc.name == "unrelated_redirect" {
					status = http.StatusFound
					w.Header().Set("Location", "https://documentation.example.invalid/help")
				}
				w.WriteHeader(status)
				// Variable values and padding share the same JSON structure.
				_, _ = fmt.Fprintf(w, `{"id":%d,"padding":%q,"note":"baseline-note","text":"ffuuzz_acceptance_marker"}`,
					n, strings.Repeat("x", 256*int(n%3+1)))
			}))
			defer server.Close()
			session := model.RecordingSession{ID: "noise", Entries: []model.Exchange{{
				RequestID: "target", Request: model.RequestData{
					Method: "GET", Path: "/dynamic", Headers: http.Header{"X-Input": {"reader"}},
				},
			}}}
			pipeline := newCampaignPipeline(model.MutationConfig{
				Headers: true, Header: []string{"dict_substitute"}, Intensity: 1,
				HeaderDictionary: map[string][]string{"X-Input": {"ffuuzz_acceptance_marker"}},
			})
			run := runHTTPAcceptance(t, server.URL, session, pipeline, nil, tc.cfg, 7, false)
			if len(run.findings) != 0 || probes.Load() == 0 || run.stats.MutationsApplied != 1 {
				t.Fatalf("background noise produced a finding or skipped the candidate: findings=%d requests=%d probes=%d stats=%+v",
					len(run.findings), requests.Load(), probes.Load(), run.stats)
			}
			if run.stats.RequestsSent != requests.Load() {
				t.Fatal("control traffic was not included in request accounting")
			}
		})
	}
}

// An observed 5xx on every request is not proof that the mutation caused it.
func TestHTTPDetectorAcceptanceUnhealthyControl(t *testing.T) {
	var probes atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Required") == "" {
			probes.Add(1)
		}
		http.Error(w, "application unavailable", http.StatusInternalServerError)
	}))
	defer server.Close()
	session := model.RecordingSession{ID: "unhealthy", Entries: []model.Exchange{{
		RequestID: "target", Request: model.RequestData{Method: "GET", Path: "/", Headers: http.Header{"X-Required": {"present"}}},
	}}}
	run := runHTTPAcceptance(t, server.URL, session,
		newCampaignPipeline(model.MutationConfig{Headers: true, Header: []string{"remove"}, Intensity: 1}),
		nil, model.AnomalyConfig{Detect5xx: true}, 7, false)
	if len(run.findings) != 1 || probes.Load() == 0 {
		t.Fatal("the server error was not observed")
	}
	finding := run.findings[0]
	if run.status[finding.ID] != model.FindingUnconfirmed || finding.Details.ServerErrorEvidence == nil ||
		finding.Details.ServerErrorEvidence.Verdict != "baseline_server_error" {
		t.Fatal("an unhealthy control falsely confirmed mutation causality")
	}
}

// Keep a known semantic blind spot visible: accepting an expired, validly signed
// JWT can produce exactly the same HTTP response as a legitimate request.
func TestHTTPDetectorAcceptanceExpiredJWTNeedsSemanticOracle(t *testing.T) {
	key := []byte("local-fixture-key-not-a-production-secret")
	sign := func(payload string) string {
		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
		claims := base64.RawURLEncoding.EncodeToString([]byte(payload))
		unsigned := header + "." + claims
		mac := hmac.New(sha256.New, key)
		_, _ = mac.Write([]byte(unsigned))
		return unsigned + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	}
	var acceptedExpired atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), ".")
		if len(parts) != 3 {
			http.Error(w, "invalid token", http.StatusUnauthorized)
			return
		}
		mac := hmac.New(sha256.New, key)
		_, _ = mac.Write([]byte(parts[0] + "." + parts[1]))
		signature, err := base64.RawURLEncoding.DecodeString(parts[2])
		if err != nil || !hmac.Equal(mac.Sum(nil), signature) {
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
		payload, err := base64.RawURLEncoding.DecodeString(parts[1])
		var claims struct {
			Subject string `json:"sub"`
			Expires int64  `json:"exp"`
		}
		if err != nil || json.Unmarshal(payload, &claims) != nil || claims.Subject != "reader" {
			http.Error(w, "invalid claims", http.StatusUnauthorized)
			return
		}
		// The planted bug verifies the signature but ignores expiration.
		if claims.Expires == 1 {
			acceptedExpired.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"account":"reader"}`)
	}))
	defer server.Close()
	session := model.RecordingSession{ID: "jwt", Entries: []model.Exchange{{
		RequestID: "target", Request: model.RequestData{
			Method: "GET", Path: "/account",
			Headers: http.Header{"Authorization": {"Bearer " + sign(`{"sub":"reader","exp":4102444800}`)}},
		},
	}}}
	pipeline := newCampaignPipeline(model.MutationConfig{
		Auth: true, AuthOps: []string{"jwt_expired"}, AuthHMACKey: string(key), Intensity: 1,
	})
	cfg := model.AnomalyConfig{
		Detect5xx: true, DetectStatusCodeChanges: true, DetectResponseSize: true,
		DetectHeaderChanges: true, DetectDiff: true, DetectConnectionResets: true,
		DetectRedirects: true, DetectReflections: true, LatencyMultiplier: 3, LatencyMinDeltaMs: 10000,
	}
	run := runHTTPAcceptance(t, server.URL, session, pipeline, nil, cfg, 7, false)
	if acceptedExpired.Load() == 0 || run.stats.MutationsApplied != 1 {
		t.Fatal("the correctly re-signed expired JWT did not reach the application")
	}
	if len(run.findings) != 0 {
		t.Fatal("identical responses must not invent a formal anomaly")
	}
	t.Log("KNOWN LIMIT: expired JWT accepted; no response anomaly; authorization expectations are required for a semantic finding")
}

// Basic sequence deletion cannot prove the missing setup caused the failure:
// current controls restore a request, not an omitted earlier session step.
func TestHTTPSequenceAcceptanceMissingPreparationNeedsSequenceControl(t *testing.T) {
	var missing atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/session":
			http.SetCookie(w, &http.Cookie{Name: "stage", Value: "initial", Path: "/"})
		case "/prepare":
			http.SetCookie(w, &http.Cookie{Name: "stage", Value: "ready", Path: "/"})
		case "/consume":
			cookie, err := r.Cookie("stage")
			if err != nil || cookie.Value != "ready" {
				missing.Add(1)
				http.Error(w, "missing preparation", http.StatusInternalServerError)
			}
		}
	}))
	defer server.Close()
	session := model.RecordingSession{ID: "sequence", Entries: []model.Exchange{
		{RequestID: "session", Request: model.RequestData{Method: "GET", Path: "/session"}},
		{RequestID: "prepare", Request: model.RequestData{Method: "GET", Path: "/prepare"}},
		{RequestID: "consume", Request: model.RequestData{Method: "GET", Path: "/consume"}},
	}}
	pipeline := newCampaignPipeline(model.MutationConfig{Sequence: true, Intensity: 1})
	cfg := model.AnomalyConfig{Detect5xx: true}
	healthy := runHTTPAcceptance(t, server.URL, session, pipeline, nil, cfg, 7, false)
	if len(healthy.findings) != 0 || missing.Load() != 0 {
		t.Fatal("the complete recorded workflow must be healthy")
	}
	sequence := &mutate.SeqMutator{EnabledOps: []string{"drop"}}
	var seed int64
	for ; seed < 128; seed++ {
		result := sequence.Mutate(session.Entries, rand.New(rand.NewSource(seed)), 1)
		if len(result.Exchanges) == 2 && result.Exchanges[1].RequestID == "consume" {
			break
		}
	}
	if seed == 128 {
		t.Fatal("could not select setup deletion")
	}
	run := runHTTPAcceptance(t, server.URL, session, pipeline, sequence, cfg, seed, true)
	if len(run.findings) != 1 || missing.Load() == 0 {
		t.Fatal("missing preparation was not exercised")
	}
	finding := run.findings[0]
	if !strings.Contains(finding.MutationType, "seq:drop") || run.status[finding.ID] != model.FindingUnconfirmed {
		t.Fatal("sequence provenance lost or unsupported sequence causality falsely confirmed")
	}
	if httpAcceptanceReproduce(t, run, finding) == string(model.ReproduceConfirmed) {
		t.Fatal("request-only controls cannot confirm omitted setup")
	}
	t.Log("KNOWN LIMIT: setup deletion observed; request-only controls remain unhealthy; dependency-aware sequence confirmation belongs to 1.3")
}
