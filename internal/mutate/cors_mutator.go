package mutate

import (
	"maps"
	"math/rand"
	"net"
	"net/url"
	"slices"

	"ffuuzz/internal/model"
)

// CORSMutator generates policy probes; it does not infer a CORS vulnerability
// merely from a response status. Browser-side credentials and ACAO/ACAC checks
// remain necessary when interpreting results
type CORSMutator struct {
	MaxURLLen  int
	MaxBodyLen int
	EnabledOps []string
	MaxHdrLen  int
}

var allCORSOps = []string{"origin_null", "origin_untrusted", "origin_suffix", "origin_scheme", "referer_mismatch", "preflight", "request_headers", "response_header_spoof"}

func (m *CORSMutator) Mutate(ex model.Exchange, rng *rand.Rand, intensity float64) MutationResult {
	ops := resolveOps(m.EnabledOps, allCORSOps)

	if r, stop := mutationGuard(ex, rng, intensity, ops, allCORSOps); stop {
		return r
	}

	op := ops[rng.Intn(len(ops))]
	out := cloneExchange(ex)
	if out.Request.Headers == nil {
		out.Request.Headers = map[string][]string{}
	}
	origin := firstHeaderValue(ex.Request.Headers, "Origin")
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" {
		u = &url.URL{Scheme: "https", Host: "example.invalid"}
	}
	switch op {
	case "origin_null":
		setHeader(out.Request.Headers, "Origin", "null")
	case "origin_untrusted":
		setHeader(out.Request.Headers, "Origin", "https://ffz-"+randomAlphaNum(rng, 8)+".example.invalid")
	case "origin_suffix":
		if net.ParseIP(u.Hostname()) != nil {
			return mutationOutcome(ex, MutationSkipped, "origin_suffix_requires_dns_host")
		}
		setHeader(out.Request.Headers, "Origin", u.Scheme+"://"+u.Hostname()+".example.invalid")
	case "origin_scheme":
		scheme := "http"
		if u.Scheme == "http" {
			scheme = "https"
		}
		setHeader(out.Request.Headers, "Origin", scheme+"://"+u.Host)
	case "referer_mismatch":
		setHeader(out.Request.Headers, "Referer", "https://example.invalid/ffuuzz/referer")
		if origin == "" {
			setHeader(out.Request.Headers, "Origin", "null")
		}
	case "preflight":
		method := ex.Request.Method
		if method == "" || method == "OPTIONS" {
			method = "POST"
		}
		out.Request.Method = "OPTIONS"
		out.Request.BodyB64 = ""
		deleteHeader(out.Request.Headers, "Content-Length")
		deleteHeader(out.Request.Headers, "Content-Type")
		deleteHeader(out.Request.Headers, "Cookie")
		deleteHeader(out.Request.Headers, "Authorization")
		out.Request.BodyTruncated = false
		suppressCookieJar(&out)
		setHeader(out.Request.Headers, "Origin", "https://example.invalid")
		setHeader(out.Request.Headers, "Access-Control-Request-Method", method)
		setHeader(out.Request.Headers, "Access-Control-Request-Headers", "authorization, content-type, x-ffuuzz-probe")
	case "request_headers":
		setHeader(out.Request.Headers, "Access-Control-Request-Headers", "authorization, x-ffuuzz-probe")
		setHeader(out.Request.Headers, "Origin", "https://example.invalid")
	case "response_header_spoof":
		setHeader(out.Request.Headers, "Access-Control-Allow-Origin", "*")
		setHeader(out.Request.Headers, "Access-Control-Allow-Credentials", "true")
	default:
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}
	if m.MaxHdrLen > 0 && !headersWithinBudget(out.Request.Headers, m.MaxHdrLen) {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}
	if out.Request.Method == ex.Request.Method && equalHeaders(out.Request.Headers, ex.Request.Headers) {
		return mutationOutcome(ex, MutationSkipped, "operator_not_applicable")
	}
	return finishMutation(ex, out, "cors", op, "semantic", m.MaxURLLen, m.MaxHdrLen, m.MaxBodyLen)
}
func equalHeaders(a, b map[string][]string) bool {
	return maps.EqualFunc(a, b, slices.Equal[[]string])
}
