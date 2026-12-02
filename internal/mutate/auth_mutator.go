package mutate

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/rand"
	"net/url"
	"strings"

	"ffuuzz/internal/model"
)

// AuthMutator uses the caller's RNG; one instance can be shared by workers.
// HMACKey optionally re-signs HS256 claim probes on a controlled test fixture.
// ConfusionKey is the fixture's public-key bytes, used as an HMAC key for the
// explicit algorithm-confusion probe. No key is discovered or fetched here.
type AuthMutator struct {
	MaxURLLen    int
	EnabledOps   []string
	MaxHdrLen    int
	MaxBodyLen   int
	HMACKey      []byte
	ConfusionKey []byte
}

var allAuthOps = []string{"jwt_algorithm_confusion", "jwt_none", "jwt_signature_remove", "jwt_expired", "jwt_wrong_audience", "cookie_tamper", "cookie_remove", "csrf_remove", "csrf_mismatch"}

func (m *AuthMutator) Mutate(ex model.Exchange, rng *rand.Rand, intensity float64) MutationResult {
	if !headersWithinBudget(ex.Request.Headers, headerBudget(m.MaxHdrLen)) {
		return mutationOutcome(ex, MutationSkipped, "header_budget_exceeded")
	}
	ops := resolveOps(m.EnabledOps, allAuthOps)

	if r, stop := mutationGuard(ex, rng, intensity, ops, allAuthOps); stop {
		return r
	}

	var applicable []string
	auth := firstHeaderValue(ex.Request.Headers, "Authorization")
	jwt := strings.HasPrefix(strings.ToLower(auth), "bearer ") && len(strings.Split(strings.TrimSpace(auth[7:]), ".")) == 3
	for _, op := range ops {
		switch {
		case strings.HasPrefix(op, "jwt_"):
			if jwt {
				applicable = append(applicable, op)
			}
		case strings.HasPrefix(op, "cookie_"):
			if firstHeaderValue(ex.Request.Headers, "Cookie") != "" {
				applicable = append(applicable, op)
			}
		case strings.HasPrefix(op, "csrf_"):
			if hasCSRF(ex) {
				applicable = append(applicable, op)
			}
		}
	}
	if len(applicable) == 0 {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}
	op := applicable[rng.Intn(len(applicable))]
	out := cloneExchange(ex)
	if out.Request.Headers == nil {
		out.Request.Headers = map[string][]string{}
	}
	switch {
	case strings.HasPrefix(op, "jwt_"):
		if (op == "jwt_expired" || op == "jwt_wrong_audience") && len(m.HMACKey) == 0 {
			return mutationOutcome(ex, MutationSkipped, "jwt_claims_require_signing_key")
		}
		token, ok := m.mutateJWT(strings.TrimSpace(auth[7:]), op, rng)
		if !ok {
			return mutationOutcome(ex, MutationSkipped, "invalid_jwt_or_inapplicable_signing_key")
		}
		if m.MaxHdrLen > 0 && len(token)+7 > m.MaxHdrLen {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
		setHeader(out.Request.Headers, "Authorization", "Bearer "+token)
	case strings.HasPrefix(op, "cookie_"):
		var pairs []string
		for _, k := range mapKeys(ex.Request.Headers) {
			if strings.EqualFold(k, "Cookie") {
				for _, v := range ex.Request.Headers[k] {
					for _, p := range strings.Split(v, ";") {
						if strings.TrimSpace(p) != "" {
							pairs = append(pairs, strings.TrimSpace(p))
						}
					}
				}
			}
		}
		if len(pairs) == 0 {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
		idx := rng.Intn(len(pairs))
		if op == "cookie_remove" {
			pairs = append(pairs[:idx], pairs[idx+1:]...)
		} else {
			name, _, _ := strings.Cut(pairs[idx], "=")
			pairs[idx] = name + "=ffz_" + randomAlphaNum(rng, 12)
		}
		deleteHeader(out.Request.Headers, "Cookie")
		if len(pairs) > 0 {
			setHeader(out.Request.Headers, "Cookie", strings.Join(pairs, "; "))
		}
		suppressCookieJar(&out)
	case strings.HasPrefix(op, "csrf_"):
		changed := false
		for _, k := range mapKeys(out.Request.Headers) {
			if csrfName(k) {
				if op == "csrf_remove" {
					delete(out.Request.Headers, k)
				} else {
					out.Request.Headers[k] = []string{"ffz_" + randomAlphaNum(rng, 12)}
				}
				changed = true
			}
		}
		// Leave the cookie unchanged for mismatch probes (double-submit validation).
		// Removal deletes token cookies as well, and prevents jar reinsertion.
		if op == "csrf_remove" {
			for _, k := range mapKeys(out.Request.Headers) {
				if strings.EqualFold(k, "Cookie") {
					var kept []string
					for _, v := range out.Request.Headers[k] {
						for _, p := range strings.Split(v, ";") {
							name, _, _ := strings.Cut(strings.TrimSpace(p), "=")
							if csrfName(name) {
								changed = true
							} else if strings.TrimSpace(p) != "" {
								kept = append(kept, strings.TrimSpace(p))
							}
						}
					}
					delete(out.Request.Headers, k)
					if len(kept) > 0 {
						out.Request.Headers[k] = []string{strings.Join(kept, "; ")}
					}
				}
			}
			suppressCookieJar(&out)
		}
		// Preserve repeated form fields and the lexical spelling of neighbors.
		if contentType(out) == "application/x-www-form-urlencoded" {
			body, ok := decodedBody(out, m.MaxBodyLen)
			if !ok {
				return mutationOutcome(ex, MutationSkipped, "invalid_truncated_or_oversized_body")
			}
			fields, err := rawParams(string(body))
			if err != nil {
				return mutationOutcome(ex, MutationGenerationError, "invalid_form_encoding")
			}
			raw := string(body)
			for i := len(fields) - 1; i >= 0; i-- {
				p := fields[i]
				if !csrfName(p.key) {
					continue
				}
				start, end := p.start, p.end
				if op == "csrf_remove" {
					if end < len(raw) {
						end++
					} else if start > 0 {
						start--
					}
					raw = raw[:start] + raw[end:]
				} else {
					k, _, _ := strings.Cut(raw[start:end], "=")
					raw = raw[:start] + k + "=ffz_" + randomAlphaNum(rng, 12) + raw[end:]
				}
				changed = true
			}
			if raw != string(body) {
				out.Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte(raw))
				deleteHeader(out.Request.Headers, "Content-Length")
			}
		}
		if !changed && op == "csrf_mismatch" {
			setHeader(out.Request.Headers, "X-CSRF-Token", "ffz_"+randomAlphaNum(rng, 12))
			changed = true
		}
		if !changed {
			return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
		}
	}
	// Authentication semantics belong to the selected operator, not its label.
	mode := "semantic"
	if op == "jwt_none" || op == "jwt_signature_remove" || op == "jwt_algorithm_confusion" {
		mode = "invalid_auth"
	}
	return finishMutation(ex, out, "auth", op, mode, m.MaxURLLen, m.MaxHdrLen, m.MaxBodyLen)
}
func suppressCookieJar(ex *model.Exchange) {
	if ex.ReplayState == nil {
		ex.ReplayState = &model.ReplayState{}
	}
	ex.ReplayState.SuppressCookies = true
}
func csrfName(s string) bool {
	s = strings.ToLower(strings.NewReplacer("-", "", "_", "").Replace(s))
	return s == "csrf" || s == "xsrf" || s == "csrftoken" || s == "xsrftoken" || s == "xcsrftoken" || s == "xxsrftoken" || s == "authenticitytoken"
}
func hasCSRF(ex model.Exchange) bool {
	for k, v := range ex.Request.Headers {
		if csrfName(k) {
			return true
		}
		if strings.EqualFold(k, "Cookie") {
			for _, line := range v {
				for _, p := range strings.Split(line, ";") {
					n, _, _ := strings.Cut(strings.TrimSpace(p), "=")
					if csrfName(n) {
						return true
					}
				}
			}
		}
	}
	if contentType(ex) == "application/x-www-form-urlencoded" {
		if b, ok := decodedBody(ex, 0); ok {
			q, _ := url.ParseQuery(string(b))
			for k := range q {
				if csrfName(k) {
					return true
				}
			}
		}
	}
	return false
}

func (m *AuthMutator) mutateJWT(token, op string, rng *rand.Rand) (string, bool) {
	if len(token) > 65536 {
		return token, false
	}
	p := strings.Split(token, ".")
	if len(p) != 3 {
		return token, false
	}
	decode := func(s string) (map[string]json.RawMessage, bool) {
		b, e := base64.RawURLEncoding.DecodeString(s)
		if e != nil {
			return nil, false
		}
		var v map[string]json.RawMessage
		if !json.Valid(b) {
			return nil, false
		}
		parser := jsonSpanParser{body: b}
		if _, err := parser.parse("", 0); err != nil {
			return nil, false
		}
		e = json.Unmarshal(b, &v)
		return v, e == nil && v != nil
	}
	h, ok := decode(p[0])
	if !ok {
		return token, false
	}
	c, ok := decode(p[1])
	if !ok {
		return token, false
	}
	var alg string
	if json.Unmarshal(h["alg"], &alg) != nil || alg == "" {
		return token, false
	}
	signKey := []byte(nil)
	switch op {
	case "jwt_none":
		h["alg"] = json.RawMessage(`"none"`)
		p[2] = ""
	case "jwt_algorithm_confusion":
		// The classic confusion probe changes an asymmetric algorithm to HS256
		// and signs with the fixture's public-key bytes as the HMAC secret
		// Without an explicit key this would only create a malformed token and
		// would not actually exercise algorithm-confusion handling
		if (alg != "RS256" && alg != "RS384" && alg != "RS512" && alg != "ES256" && alg != "ES384" && alg != "ES512" && alg != "EdDSA" && alg != "PS256" && alg != "PS384" && alg != "PS512") || len(m.ConfusionKey) == 0 {
			return token, false
		}
		h["alg"] = json.RawMessage(`"HS256"`)
		signKey = m.ConfusionKey
	case "jwt_signature_remove":
		p[2] = ""
	case "jwt_expired":
		c["exp"] = json.RawMessage(`1`)
		if alg != "HS256" || len(m.HMACKey) == 0 || !validHS256(p, m.HMACKey) {
			return token, false
		}
		signKey = m.HMACKey
	case "jwt_wrong_audience":
		c["aud"], _ = json.Marshal("ffuuzz-invalid-audience-" + randomAlphaNum(rng, 8))
		if alg != "HS256" || len(m.HMACKey) == 0 || !validHS256(p, m.HMACKey) {
			return token, false
		}
		signKey = m.HMACKey
	default:
		return token, false
	}
	// Preserve untouched segments verbatim: re-marshalling them changes signed bytes
	if op == "jwt_none" || op == "jwt_algorithm_confusion" {
		b, _ := json.Marshal(h)
		p[0] = base64.RawURLEncoding.EncodeToString(b)
	}
	if op == "jwt_expired" || op == "jwt_wrong_audience" {
		b, _ := json.Marshal(c)
		p[1] = base64.RawURLEncoding.EncodeToString(b)
	}
	if len(signKey) > 0 {
		mac := hmac.New(sha256.New, signKey)
		_, _ = mac.Write([]byte(p[0] + "." + p[1]))
		p[2] = base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	}
	result := strings.Join(p, ".")
	return result, result != token
}

func validHS256(parts []string, key []byte) bool {
	if len(parts) != 3 {
		return false
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(parts[0] + "." + parts[1]))
	return hmac.Equal(signature, mac.Sum(nil))
}
