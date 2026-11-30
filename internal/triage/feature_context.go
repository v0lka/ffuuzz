package triage

import (
	"net/url"
	"path"
	"strings"
	"unicode"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

// Reports share the finite endpoint vocabulary used by evidence features.
func ReportEndpointCategory(raw string) string { return featureEndpointPattern(raw) }

// A finite route vocabulary captures structure without retaining private paths.
func featureEndpointPattern(raw string) string {
	if raw == "" || len(raw) > 4096 || strings.IndexFunc(raw, unicode.IsControl) >= 0 {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.Path != "" && !strings.HasPrefix(u.Path, "/") || strings.IndexFunc(u.Path, unicode.IsControl) >= 0 {
		return ""
	}
	if u.Path == "" && u.Host == "" {
		return ""
	}
	segments := strings.FieldsFunc(u.Path, func(r rune) bool { return r == '/' })
	if len(segments) == 0 {
		return "root"
	}
	parameterized := false
	for _, segment := range segments {
		switch strings.ToLower(segment) {
		case "auth", "oauth", "oauth2", "login", "logout", "signin", "signup", "token", "authorize", "sessions":
			return "auth"
		}
		parameterized = parameterized || featurePathParameter(segment)
	}
	switch strings.ToLower(path.Ext(segments[len(segments)-1])) {
	case ".html", ".htm", ".js", ".mjs", ".css", ".png", ".jpg", ".jpeg", ".gif", ".svg", ".ico", ".woff", ".woff2", ".map":
		return "static"
	}
	if parameterized {
		return "parameterized"
	}
	return "literal"
}

func featurePathParameter(s string) bool {
	if len(s) > 1 && s[0] == ':' || len(s) > 2 && s[0] == '{' && s[len(s)-1] == '}' {
		return true
	}
	if _, err := uuid.Parse(s); err == nil {
		return true
	}
	digits, hexadecimal, token := true, true, true
	for _, c := range s {
		digits = digits && c >= '0' && c <= '9'
		hexadecimal = hexadecimal && (c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F')
		token = token && (c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c == '-' || c == '_')
	}
	return s != "" && digits || len(s) >= 16 && hexadecimal || len(s) >= 24 && token
}

// Only mutation families survive projection; operator suffixes and payloads do not.
func featureMutationType(f *model.Finding, p *model.ArtifactPayload) string {
	ops := p.MutationOps
	if len(ops) == 0 {
		ops = f.MutationOps
	}
	if len(ops) == 0 && f.MutationType != "" {
		ops = []string{f.MutationType}
	}
	if len(ops) > 64 {
		return ""
	}
	family := ""
	for _, op := range ops {
		if op == "" {
			continue
		}
		name := "other"
		if len(op) <= 256 {
			prefix, _, _ := strings.Cut(op, ":")
			switch prefix {
			case "uri", "header", "json", "param", "xml", "multipart", "auth", "cors", "encoding", "graphql", "grammar", "primitive":
				name = prefix
			case "seq":
				name = "sequence"
			}
		}
		if family != "" && family != name {
			return "combined"
		}
		family = name
	}
	return family
}

// Only finished, internally consistent controlled trials establish a success rate.
func featureReproduction(source, verdict string, runs, completed, matched, controls, samples int) *model.FeatureReproduction {
	if runs < 3 || runs > 20 || completed != runs || matched < 0 || matched > completed || controls != runs || samples != 3*runs {
		return nil
	}
	if verdict != "confirmed" && verdict != "not_reproduced" || (verdict == "confirmed") != (matched > runs/2) {
		return nil
	}
	return &model.FeatureReproduction{Source: source, CompletedRuns: completed, MatchedRuns: matched}
}

// Saved aggregates must agree with the selected proof's own trial observations.
func featureServerReproduction(source string, e *model.ServerErrorEvidence) *model.FeatureReproduction {
	r := featureReproduction(source, e.Verdict, e.Runs, e.CompletedRuns, e.MatchedRuns, e.HealthyControlPairs, len(e.Samples))
	if r == nil || e.HTTPStatus < 500 || e.HTTPStatus > 599 {
		return nil
	}
	matched := 0
	for _, s := range e.Samples {
		if s.Role != "candidate" && (s.Outcome != "response" || s.HTTPStatus >= 500) {
			return nil
		}
		if s.Role == "candidate" && s.Outcome == "server_error" && s.HTTPStatus == e.HTTPStatus {
			matched++
		}
	}
	if matched != e.MatchedRuns {
		return nil
	}
	return r
}

func featureTimeoutReproduction(source string, e *model.TimeoutEvidence) *model.FeatureReproduction {
	r := featureReproduction(source, e.Verdict, e.Runs, e.CompletedRuns, e.MatchedRuns, e.HealthyControlPairs, len(e.Samples))
	if r == nil {
		return nil
	}
	timeouts := 0
	for _, s := range e.Samples {
		if s.Role != "candidate" && s.Outcome != "response" {
			return nil
		}
		if s.Role == "candidate" && s.Outcome == "timeout" {
			timeouts++
		}
	}
	// A timeout in another phase may be a valid nonmatching candidate trial.
	if timeouts < e.MatchedRuns {
		return nil
	}
	return r
}

func featureFormalReproduction(source string, e *model.FormalEvidence) *model.FeatureReproduction {
	controls := -1
	if e.ControlSamples == 2*e.Runs {
		controls = e.Runs
	}
	r := featureReproduction(source, e.Verdict, e.Runs, e.CompletedRuns, e.MatchedRuns, controls, len(e.Samples))
	if r == nil {
		return nil
	}
	matched := 0
	for _, s := range e.Samples {
		if s.Role != "candidate" && (s.Matched || s.Outcome != "response") {
			return nil
		}
		if s.Role == "candidate" && s.Matched {
			matched++
		}
	}
	if matched != e.MatchedRuns {
		return nil
	}
	return r
}

func featureTrialsComplete(samples []model.EvidenceSample, runs int) bool {
	if runs < 3 || runs > 20 || len(samples) != 3*runs {
		return false
	}
	var seen [21][3]bool
	for _, s := range samples {
		if s.Run < 1 || s.Run > runs {
			return false
		}
		role := -1
		switch s.Role {
		case "control_before":
			role = 0
		case "candidate":
			role = 1
		case "control_after":
			role = 2
		}
		if role < 0 || seen[s.Run][role] || s.Outcome != "response" && s.Outcome != "server_error" && s.Outcome != "timeout" && s.Outcome != "transport_error" {
			return false
		}
		if (s.Outcome == "response" || s.Outcome == "server_error") && (s.Status < 100 || s.Status > 599) {
			return false
		}
		seen[s.Run][role] = true
	}
	return true
}
