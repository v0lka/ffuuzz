package mutate

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func testJWT() string {
	return base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"7","exp":4102444800,"aud":"fixture","large":9007199254740993}`)) + ".c2ln"
}
func TestAuthProtocolOperators(t *testing.T) {
	for _, op := range allAuthOps {
		t.Run(op, func(t *testing.T) {
			ex := protocolExchange("application/x-www-form-urlencoded", "csrf_token=old&keep=1")
			ex.Request.Headers["authorization"] = []string{"Bearer " + testJWT()}
			ex.Request.Headers["Cookie"] = []string{"session=abc; XSRF-TOKEN=old"}
			ex.Request.Headers["X-CSRF-Token"] = []string{"old"}
			m := &AuthMutator{EnabledOps: []string{op}}
			if op == "jwt_expired" || op == "jwt_wrong_audience" {
				m.HMACKey = []byte("fixture-key")
				ex.Request.Headers["authorization"] = []string{"Bearer " + signedFixtureJWT(m.HMACKey)}
			}
			if op == "jwt_algorithm_confusion" {
				m.ConfusionKey = []byte("fixture-public-key")
			}
			r := m.Mutate(ex, newRNG(2), 1)
			if len(r.Operators) != 1 {
				t.Fatal("not applied")
			}
			if strings.HasPrefix(op, "jwt_") {
				token := strings.TrimPrefix(firstHeaderValue(r.Exchange.Request.Headers, "Authorization"), "Bearer ")
				p := strings.Split(token, ".")
				if len(p) != 3 {
					t.Fatal("JWT must have three segments")
				}
				if (op == "jwt_signature_remove" || op == "jwt_none") && p[2] != "" {
					t.Fatal("signature not removed")
				}
				b, _ := base64.RawURLEncoding.DecodeString(p[1])
				if !strings.Contains(string(b), "9007199254740993") {
					t.Fatal("numeric precision lost")
				}
			}
			if strings.HasPrefix(op, "cookie_") && (r.Exchange.ReplayState == nil || !r.Exchange.ReplayState.SuppressCookies) {
				t.Fatal("cookie jar can undo mutation")
			}
			assertReproducible(t, m, ex)
		})
	}
}
func TestAuthMalformedAndSignedClaims(t *testing.T) {
	m := &AuthMutator{EnabledOps: []string{"jwt_none"}}
	token := base64.RawURLEncoding.EncodeToString([]byte(`null`)) + "." + base64.RawURLEncoding.EncodeToString([]byte(`null`)) + ".sig"
	ex := protocolExchange("text/plain", "")
	ex.Request.Headers["Authorization"] = []string{"Bearer " + token}
	if r := m.Mutate(ex, newRNG(2), 1); len(r.Operators) != 0 {
		t.Fatal("null JWT accepted")
	}
	m = &AuthMutator{HMACKey: []byte("fixture-key")}
	token = signedFixtureJWT(m.HMACKey)
	out, ok := m.mutateJWT(token, "jwt_expired", newRNG(2))
	if !ok {
		t.Fatal("no mutation")
	}
	p := strings.Split(out, ".")
	mac := hmac.New(sha256.New, m.HMACKey)
	_, _ = mac.Write([]byte(p[0] + "." + p[1]))
	if p[2] != base64.RawURLEncoding.EncodeToString(mac.Sum(nil)) {
		t.Fatal("claim not resigned")
	}
	b, _ := base64.RawURLEncoding.DecodeString(p[1])
	var c map[string]json.RawMessage
	_ = json.Unmarshal(b, &c)
	if string(c["exp"]) != "1" {
		t.Fatal("expiration not deterministic")
	}
}

func signedFixtureJWT(key []byte) string {
	token := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256"}`)) + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":4102444800,"aud":"fixture","large":9007199254740993}`))
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(token))
	return token + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func TestAuthAlgorithmConfusionRequiresFixtureKey(t *testing.T) {
	ex := protocolExchange("text/plain", "")
	ex.Request.Headers["Authorization"] = []string{"Bearer " + testJWT()}
	m := &AuthMutator{EnabledOps: []string{"jwt_algorithm_confusion"}}
	if r := m.Mutate(ex, newRNG(2), 1); len(r.Operators) != 0 {
		t.Fatal("algorithm confusion must not emit a malformed probe without a fixture key")
	}

	m.ConfusionKey = []byte("fixture-public-key")
	r := m.Mutate(ex, newRNG(2), 1)
	if len(r.Operators) != 1 {
		t.Fatal("algorithm confusion probe not applied with fixture key")
	}
	parts := strings.Split(strings.TrimPrefix(firstHeaderValue(r.Exchange.Request.Headers, "Authorization"), "Bearer "), ".")
	if len(parts) != 3 {
		t.Fatal("invalid JWT")
	}
	var header map[string]any
	hb, _ := base64.RawURLEncoding.DecodeString(parts[0])
	_ = json.Unmarshal(hb, &header)
	if header["alg"] != "HS256" {
		t.Fatalf("alg = %v, want HS256", header["alg"])
	}
	mac := hmac.New(sha256.New, m.ConfusionKey)
	_, _ = mac.Write([]byte(parts[0] + "." + parts[1]))
	if parts[2] != base64.RawURLEncoding.EncodeToString(mac.Sum(nil)) {
		t.Fatal("algorithm confusion token not signed with fixture public-key bytes")
	}
}
