// Package policy validates immutable, user-approved autopilot authority.
// It does not resolve secrets, send requests, or grant authority from model text.
package policy

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

var (
	ErrInvalid = errors.New("invalid autopilot constraints")
	ErrDenied  = errors.New("autopilot permission denied")
)

const MaxBytes = 64 << 10

type target struct {
	Origin       string   `json:"origin"`
	AllowPaths   []string `json:"allow_paths"`
	ExcludePaths []string `json:"exclude_paths"`
	Methods      []string `json:"methods"`
}

type credential struct {
	Ref          string   `json:"ref"`
	Destinations []string `json:"destinations"`
	Headers      []string `json:"headers"`
}

type document struct {
	SchemaVersion int                 `json:"schema_version"`
	Targets       []target            `json:"targets"`
	Credentials   []credential        `json:"credentials"`
	Tools         map[string][]string `json:"tools"`
	Redirects     string              `json:"redirects"`
}

// Policy is immutable after Parse. Methods are safe for concurrent use.
type Policy struct {
	doc       document
	canonical []byte
	sensitive map[string]bool
}

// Parse accepts one strict UTF-8 JSON object. All top-level fields and all
// target/credential fields are required, including empty exclusion/credential
// arrays. An absent role or an empty tool list grants no tools to that role.
func Parse(raw []byte) (*Policy, error) {
	if len(raw) == 0 || len(raw) > MaxBytes || !utf8.Valid(raw) || !uniqueJSON(raw) {
		return nil, ErrInvalid
	}
	root, ok := fields(raw, "schema_version", "targets", "credentials", "tools", "redirects")
	if !ok {
		return nil, ErrInvalid
	}
	var targets, credentials []json.RawMessage
	if json.Unmarshal(root["targets"], &targets) != nil || targets == nil || len(targets) == 0 || len(targets) > 32 ||
		json.Unmarshal(root["credentials"], &credentials) != nil || credentials == nil || len(credentials) > 64 {
		return nil, ErrInvalid
	}
	for _, item := range targets {
		if _, valid := fields(item, "origin", "allow_paths", "exclude_paths", "methods"); !valid {
			return nil, ErrInvalid
		}
	}
	for _, item := range credentials {
		if _, valid := fields(item, "ref", "destinations", "headers"); !valid {
			return nil, ErrInvalid
		}
	}
	var doc document
	if json.Unmarshal(raw, &doc) != nil || doc.SchemaVersion != 1 || doc.Tools == nil ||
		(doc.Redirects != "none" && doc.Redirects != "same_origin") {
		return nil, ErrInvalid
	}
	p := &Policy{doc: doc, sensitive: map[string]bool{
		"authorization": true, "cookie": true, "proxy-authorization": true,
		"x-api-key": true, "api-key": true, "x-auth-token": true, "x-access-token": true,
	}}
	origins := map[string]bool{}
	for i := range p.doc.Targets {
		t := &p.doc.Targets[i]
		origin, valid := canonicalOrigin(t.Origin)
		if !valid || origins[origin] || !paths(t.AllowPaths, false) || !paths(t.ExcludePaths, true) || !methods(t.Methods) {
			return nil, ErrInvalid
		}
		t.Origin, origins[origin] = origin, true
		sort.Strings(t.AllowPaths)
		sort.Strings(t.ExcludePaths)
		sort.Strings(t.Methods)
	}
	refs := map[string]bool{}
	for i := range p.doc.Credentials {
		c := &p.doc.Credentials[i]
		if !reference(c.Ref) || refs[c.Ref] || len(c.Destinations) == 0 || len(c.Destinations) > 32 || len(c.Headers) == 0 || len(c.Headers) > 32 {
			return nil, ErrInvalid
		}
		refs[c.Ref] = true
		seen := map[string]bool{}
		for j, destination := range c.Destinations {
			origin, valid := canonicalOrigin(destination)
			if !valid || !origins[origin] || seen[origin] {
				return nil, ErrInvalid
			}
			c.Destinations[j], seen[origin] = origin, true
		}
		seen = map[string]bool{}
		for j, header := range c.Headers {
			header = strings.ToLower(header)
			if !token(header) || len(header) > 128 || !credentialHeader(header) || seen[header] {
				return nil, ErrInvalid
			}
			c.Headers[j], seen[header], p.sensitive[header] = header, true, true
		}
		sort.Strings(c.Destinations)
		sort.Strings(c.Headers)
	}
	for role, tools := range p.doc.Tools {
		allowed, found := hostTools[role]
		if !found || tools == nil || len(tools) > len(allowed) {
			return nil, ErrInvalid
		}
		seen := map[string]bool{}
		for _, tool := range tools {
			if !contains(allowed, tool) || seen[tool] {
				return nil, ErrInvalid
			}
			seen[tool] = true
		}
		sort.Strings(tools)
	}
	sort.Slice(p.doc.Targets, func(i, j int) bool { return p.doc.Targets[i].Origin < p.doc.Targets[j].Origin })
	sort.Slice(p.doc.Credentials, func(i, j int) bool { return p.doc.Credentials[i].Ref < p.doc.Credentials[j].Ref })
	p.canonical, _ = json.Marshal(p.doc)
	if len(p.canonical) > MaxBytes {
		return nil, ErrInvalid
	}
	return p, nil
}

// CanonicalJSON returns an owned serialization, suitable for hashing/storage.
func (p *Policy) CanonicalJSON() []byte {
	if p == nil {
		return nil
	}
	return bytes.Clone(p.canonical)
}

func (p *Policy) RedirectMode() string {
	if p == nil {
		return "none"
	}
	return p.doc.Redirects
}

// SameOrigin compares exact HTTP(S) scheme, normalized host and effective port.
// It never resolves DNS aliases and rejects credentials or ambiguous authority.
func SameOrigin(a, b *url.URL) bool {
	x, xok := requestOrigin(a)
	y, yok := requestOrigin(b)
	return xok && yok && x == y
}

func (p *Policy) AllowsTool(role, tool string) bool {
	return p != nil && contains(hostTools[role], tool) && contains(p.doc.Tools[role], tool)
}

// HostAllowsTool is the outer capability ceiling, independent of model text.
func HostAllowsTool(role, tool string) bool { return contains(hostTools[role], tool) }

func ToolNames(role string) []string { return append([]string{}, hostTools[role]...) }

// AuthorizeRequest checks the final URL, method, virtual host and credential
// headers. Call after substitutions and cookie-jar insertion, before every
// transport attempt. selectedRefs must come from the trusted execution adapter,
// never from model arguments. Custom secret headers must be declared as
// credential headers by that adapter's user-approved policy.
//
// To keep frozen work from gaining authority, the caller checks both its frozen
// Policy and the current approved Policy. RedirectMode is enforced separately
// by the redirect callback; a single request cannot identify its prior hop.
func (p *Policy) AuthorizeRequest(req *http.Request, selectedRefs []string) error {
	if p == nil || req == nil || req.URL == nil || len(selectedRefs) > 64 || req.URL.User != nil || req.URL.Opaque != "" || req.URL.Fragment != "" ||
		req.URL.RawFragment != "" || req.RequestURI != "" || strings.ContainsAny(req.URL.RawQuery, "\x00\r\n") {
		return ErrDenied
	}
	origin, ok := requestOrigin(req.URL)
	if !ok || !hostMatches(req.Host, req.URL) {
		return ErrDenied
	}
	for header := range req.Header {
		// Host in Header is ignored by net/http but can be interpreted by a
		// custom transport; it is never a second permitted authority.
		if strings.EqualFold(header, "host") {
			return ErrDenied
		}
	}
	var grant *target
	for i := range p.doc.Targets {
		if p.doc.Targets[i].Origin == origin {
			grant = &p.doc.Targets[i]
			break
		}
	}
	if grant == nil || !contains(grant.Methods, req.Method) {
		return ErrDenied
	}
	path := req.URL.Path
	if path == "" {
		path = "/"
	}
	if !validWirePath(req.URL, path, len(grant.ExcludePaths) > 0 || !contains(grant.AllowPaths, "/")) {
		return ErrDenied
	}
	for _, prefix := range grant.ExcludePaths {
		if within(path, prefix) {
			return ErrDenied
		}
	}
	allowed := false
	for _, prefix := range grant.AllowPaths {
		allowed = allowed || within(path, prefix)
	}
	if !allowed {
		return ErrDenied
	}
	selected := map[string]bool{}
	for _, ref := range selectedRefs {
		found := false
		for _, c := range p.doc.Credentials {
			found = found || c.Ref == ref
		}
		if !found || selected[ref] {
			return ErrDenied
		}
		selected[ref] = true
	}
	for header := range req.Header {
		header = strings.ToLower(header)
		// v1 task traffic is direct. Proxy credentials address an intermediary,
		// not the approved URL origin, and cannot be granted by this schema.
		if header == "proxy-authorization" {
			return ErrDenied
		}
		if !p.sensitive[header] {
			continue
		}
		permitted := false
		for _, c := range p.doc.Credentials {
			permitted = permitted || selected[c.Ref] && contains(c.Destinations, origin) && contains(c.Headers, header)
		}
		if !permitted {
			return ErrDenied
		}
	}
	return nil
}

func contains(values []string, value string) bool {
	for _, candidate := range values {
		if candidate == value {
			return true
		}
	}
	return false
}

// Credentials address an origin; framing and intermediary controls cannot carry them.
func credentialHeader(header string) bool {
	switch header {
	case "host", "content-length", "transfer-encoding", "connection", "te", "trailer", "upgrade", "keep-alive", "expect", "proxy-authorization", "proxy-authenticate", "proxy-connection":
		return false
	}
	return true
}

func reference(ref string) bool {
	if len(ref) == 0 || len(ref) > 128 {
		return false
	}
	for _, c := range ref {
		allowed := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("._:-", c)
		if !allowed {
			return false
		}
	}
	return true
}

func token(value string) bool {
	if value == "" {
		return false
	}
	for _, c := range value {
		allowed := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("!#$%&'*+-.^_`|~", c)
		if !allowed {
			return false
		}
	}
	return true
}

func methods(values []string) bool {
	if len(values) == 0 || len(values) > 7 {
		return false
	}
	seen := map[string]bool{}
	for _, method := range values {
		if !contains([]string{"GET", "HEAD", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"}, method) || seen[method] {
			return false
		}
		seen[method] = true
	}
	return true
}

func paths(values []string, empty bool) bool {
	if values == nil || len(values) > 64 || !empty && len(values) == 0 {
		return false
	}
	seen := map[string]bool{}
	for _, path := range values {
		if len(path) > 2048 || !utf8.ValidString(path) || path == "" || path[0] != '/' || path != "/" && strings.HasSuffix(path, "/") ||
			strings.ContainsAny(path, "%\\?#;\x00\r\n\t") || strings.Contains(path, "//") || dotSegments(path) || seen[path] {
			return false
		}
		for _, c := range path {
			if c <= ' ' || c == 127 {
				return false
			}
		}
		seen[path] = true
	}
	return true
}

func within(path, prefix string) bool {
	return prefix == "/" || path == prefix || strings.HasPrefix(path, prefix+"/")
}

func dotSegments(path string) bool {
	for _, segment := range strings.Split(path, "/") {
		if segment == "." || segment == ".." {
			return true
		}
	}
	return false
}

func validWirePath(u *url.URL, path string, restricted bool) bool {
	if len(path) > 1<<20 || !utf8.ValidString(path) || path[0] != '/' || strings.ContainsAny(path, "\\\x00\r\n") {
		return false
	}
	if u.RawPath != "" {
		decoded, err := url.PathUnescape(u.RawPath)
		if err != nil || decoded != path || u.EscapedPath() != u.RawPath {
			return false
		}
	}
	if !restricted {
		return true
	}
	// A constrained prefix must not depend on an upstream/downstream choice of
	// normalization. Reject ambiguous forms instead of cleaning the sent path.
	if strings.Contains(path, "//") || strings.ContainsAny(path, "%;?#\t") || dotSegments(path) {
		return false
	}
	for _, c := range path {
		if c <= ' ' || c == 127 {
			return false
		}
	}
	raw := strings.ToLower(u.EscapedPath())
	return !strings.Contains(raw, "%2f") && !strings.Contains(raw, "%5c") && !strings.Contains(raw, "%2e") && !strings.Contains(raw, "%25")
}

func canonicalOrigin(raw string) (string, bool) {
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || strings.ContainsAny(raw, "?#\\\r\n\t ") || u.User != nil || u.Opaque != "" || u.Path != "" && u.Path != "/" || u.RawPath != "" {
		return "", false
	}
	return requestOrigin(u)
}

func requestOrigin(u *url.URL) (string, bool) {
	if u == nil || u.User != nil || u.Opaque != "" || u.Scheme != "http" && u.Scheme != "https" || u.Host == "" ||
		strings.ContainsAny(u.Host, "%\\/?#@ \r\n\t") {
		return "", false
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || len(host) > 253 || strings.HasSuffix(host, ".") {
		return "", false
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		if addr.Zone() != "" || strings.Contains(host, ":") && !strings.HasPrefix(u.Host, "[") {
			return "", false
		}
		host = addr.String()
	} else {
		for _, label := range strings.Split(host, ".") {
			if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return "", false
			}
			for _, c := range label {
				allowed := c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-'
				if !allowed {
					return "", false
				}
			}
		}
	}
	port := u.Port()
	if port == "" {
		if strings.HasSuffix(u.Host, ":") {
			return "", false
		}
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	} else {
		parsed, err := strconv.Atoi(port)
		if err != nil || parsed < 1 || parsed > 65535 || strconv.Itoa(parsed) != port {
			return "", false
		}
	}
	return u.Scheme + "://" + net.JoinHostPort(host, port), true
}

func hostMatches(host string, u *url.URL) bool {
	if host == "" {
		return true
	}
	if strings.ContainsAny(host, "%\\/?#@ \r\n\t") {
		return false
	}
	authority, err := url.Parse(u.Scheme + "://" + host)
	if err != nil || authority.Path != "" || authority.RawQuery != "" || authority.Fragment != "" {
		return false
	}
	a, aok := requestOrigin(authority)
	b, bok := requestOrigin(u)
	return aok && bok && a == b
}

func fields(raw []byte, required ...string) (map[string]json.RawMessage, bool) {
	var object map[string]json.RawMessage
	if json.Unmarshal(raw, &object) != nil || len(object) != len(required) {
		return nil, false
	}
	for _, key := range required {
		value, ok := object[key]
		if !ok || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
			return nil, false
		}
	}
	return object, true
}

func uniqueJSON(raw []byte) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var value func(int) bool
	value = func(depth int) bool {
		if depth > 16 {
			return false
		}
		t, err := d.Token()
		if err != nil {
			return false
		}
		delim, composite := t.(json.Delim)
		if !composite {
			return true
		}
		switch delim {
		case '{':
			seen := map[string]bool{}
			for d.More() {
				key, err := d.Token()
				name, ok := key.(string)
				if err != nil || !ok || seen[name] || !value(depth+1) {
					return false
				}
				seen[name] = true
			}
		case '[':
			for d.More() {
				if !value(depth + 1) {
					return false
				}
			}
		default:
			return false
		}
		end, err := d.Token()
		return err == nil && (delim == '{' && end == json.Delim('}') || delim == '[' && end == json.Delim(']'))
	}
	if !value(0) {
		return false
	}
	_, err := d.Token()
	return err == io.EOF
}

// These exact host capabilities are independent of sp4rk profile groups.
var hostTools = map[string][]string{
	"planner":  {"get_task_context", "inspect_inputs", "ask_user", "propose_plan", "delegate_role", "get_step_result", "request_task_stop"},
	"recon":    {"inspect_inputs", "get_endpoint_tree"},
	"fuzzer":   {"get_mutation_catalog", "validate_campaign_draft", "create_campaign", "start_campaign", "get_campaign_status", "get_campaign_run", "wait_campaign_run", "list_findings", "stop_campaign"},
	"triage":   {"list_findings", "get_finding_detail", "get_finding_evidence", "reproduce_finding", "get_reproduction_attempt", "wait_reproduction_attempt", "stop_reproduction"},
	"reporter": {"get_task_report_input", "get_step_result", "get_finding_detail", "get_finding_evidence"},
}
