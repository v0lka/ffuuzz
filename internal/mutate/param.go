package mutate

import (
	"encoding/base64"
	"math/rand"
	"net/url"
	"strconv"
	"strings"

	"ffuuzz/internal/model"
)

// ParamMutator edits one occurrence without normalizing unrelated parameters.
type ParamMutator struct {
	MaxHdrLen  int
	EnabledOps []string
	MaxURLLen  int
	MaxBodyLen int
}

type rawParam struct {
	start, end int
	key, value string
	occurrence int
}

func rawParams(raw string) ([]rawParam, error) {
	var out []rawParam
	counts := map[string]int{}
	start := 0
	for _, part := range strings.Split(raw, "&") {
		if part != "" {
			if strings.Contains(part, ";") {
				return nil, url.EscapeError("unescaped semicolon")
			}
			k, v, _ := strings.Cut(part, "=")
			key, err := url.QueryUnescape(k)
			if err != nil {
				return nil, err
			}
			if _, err = url.QueryUnescape(v); err != nil {
				return nil, err
			}
			out = append(out, rawParam{start, start + len(part), key, v, counts[key]})
			counts[key]++
		}
		start += len(part) + 1
	}
	return out, nil
}

func (m *ParamMutator) Mutate(ex model.Exchange, rng *rand.Rand, intensity float64) MutationResult {
	ex = cloneExchange(ex)
	ops := resolveOps(m.EnabledOps, allParamOps)
	if r, stop := mutationGuard(ex, rng, intensity, ops, allParamOps); stop {
		return r
	}
	type surface struct {
		name, raw string
		params    []rawParam
	}
	var surfaces []surface
	if uriTargetLength(ex) > urlBudget(m.MaxURLLen) {
		return mutationOutcome(ex, MutationSkipped, "url_budget_exceeded")
	}
	q, err := rawParams(ex.Request.Query)
	if err != nil {
		return mutationOutcome(ex, MutationGenerationError, "invalid_query_encoding")
	}
	if len(q) > 0 {
		surfaces = append(surfaces, surface{"query", ex.Request.Query, q})
	}
	if contentType(ex) == "application/x-www-form-urlencoded" {
		b, ok := decodedBody(ex, m.MaxBodyLen)
		if !ok {
			return mutationOutcome(ex, MutationSkipped, "invalid_truncated_or_oversized_body")
		}
		p, err := rawParams(string(b))
		if err != nil {
			return mutationOutcome(ex, MutationGenerationError, "invalid_form_encoding")
		}
		if len(p) > 0 {
			surfaces = append(surfaces, surface{"form", string(b), p})
		}
	}
	op := ops[rng.Intn(len(ops))]
	if len(surfaces) == 0 {
		if op != "add" {
			return mutationOutcome(ex, MutationSkipped, "no_parameters")
		}
		surfaces = append(surfaces, surface{"query", ex.Request.Query, nil})
	}
	s := surfaces[rng.Intn(len(surfaces))]
	limit := bodyBudget(m.MaxBodyLen)
	if s.name == "query" {
		limit = urlBudget(m.MaxURLLen) - len(ex.Request.Path) - 1
	}
	var target rawParam
	if len(s.params) > 0 {
		target = s.params[rng.Intn(len(s.params))]
	}
	mutated := s.raw
	switch op {
	case "string_mutation", "add":
		key := "ffz"
		if op == "add" {
			for n := 0; ; n++ {
				found := false
				for _, p := range s.params {
					if p.key == key {
						found = true
						break
					}
				}
				if !found {
					break
				}
				key = "ffz" + strconv.Itoa(n)
			}
			target = rawParam{key: key}
		}
		var candidates []string
		k, _, _ := strings.Cut(s.raw[target.start:target.end], "=")
		for _, v := range fuzzStrings {
			encoded := url.QueryEscape(v)
			size := len(s.raw) - (target.end - target.start) + len(k) + 1 + len(encoded)
			if op == "add" {
				size = len(s.raw) + len(url.QueryEscape(key)) + 1 + len(encoded)
				if s.raw != "" {
					size++
				}
			}
			if size <= limit && (op == "add" || encoded != target.value) {
				candidates = append(candidates, encoded)
			}
		}
		if len(candidates) == 0 {
			return mutationOutcome(ex, MutationSkipped, "parameter_budget_exceeded")
		}
		v := candidates[rng.Intn(len(candidates))]
		if op == "add" {
			if mutated != "" {
				mutated += "&"
			}
			mutated += url.QueryEscape(key) + "=" + v
		} else {
			mutated = s.raw[:target.start] + k + "=" + v + s.raw[target.end:]
		}
	case "duplicate":
		mutated = s.raw[:target.end] + "&" + s.raw[target.start:target.end] + s.raw[target.end:]
	case "remove":
		start, end := target.start, target.end
		if end < len(s.raw) {
			end++
		} else if start > 0 {
			start--
		}
		mutated = s.raw[:start] + s.raw[end:]
	}
	if len(mutated) > limit {
		return mutationOutcome(ex, MutationSkipped, "parameter_budget_exceeded")
	}
	out := cloneExchange(ex)
	if s.name == "query" {
		out.Request.Query = mutated
	} else {
		out.Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte(mutated))
		deleteHeader(out.Request.Headers, "Content-Length")
	}
	r := finishMutation(ex, out, "param", op, "semantic", m.MaxURLLen, m.MaxHdrLen, m.MaxBodyLen)
	for i := range r.Changes {
		r.Changes[i].Target = "/request/" + s.name + "/parameters/" + escapeJSONPointer(target.key) + "/" + strconv.Itoa(target.occurrence)
	}
	return r
}
