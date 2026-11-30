package stateful

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"sort"
	"strings"

	"ffuuzz/internal/model"
)

var ErrUnresolved = errors.New("stateful producer did not provide a usable value")

// Runtime retains only referenced scalars and belongs to one ReplaySession call.
type Runtime struct {
	// The bool records whether any JSON consumer requires a numeric source.
	wanted map[string]map[model.ValueRef]bool
	live   map[string]map[model.ValueRef]scalar
	seen   map[string]bool
}

// Validate saved metadata before sending traffic, including artifacts supplied by users.
func NewRuntime(entries []model.Exchange) (*Runtime, error) {
	r := &Runtime{wanted: make(map[string]map[model.ValueRef]bool), live: make(map[string]map[model.ValueRef]scalar), seen: make(map[string]bool)}
	total := 0
	for _, ex := range entries {
		if ex.ReplayState == nil {
			continue
		}
		state := ex.ReplayState
		if len(state.Step) > 128 {
			return nil, errData
		}
		// Prefix expectations are bounded metadata, including producers with no later consumer.
		for _, ref := range state.ExpectedSources {
			total++
			if state.Step == "" || len(entries) > MaxSteps || total > MaxBindings || len(ref.Key) > 2048 || !validSource(ref) {
				return nil, errData
			}
			if r.wanted[state.Step] == nil {
				r.wanted[state.Step] = make(map[model.ValueRef]bool)
			}
			if _, known := r.wanted[state.Step][ref]; !known {
				r.wanted[state.Step][ref] = false
			}
		}
		seen := make(map[model.ValueRef]bool)
		for _, b := range state.Bindings {
			total++
			if total > MaxBindings || len(entries) > MaxSteps || b.ProducerStep == "" || len(b.ProducerStep) > 128 || len(b.RecordedValue) > maxValue || len(b.Source.Key) > 2048 || len(b.Target.Key) > 2048 || seen[b.Target] || !validSource(b.Source) || !validTarget(b.Target) {
				return nil, errData
			}
			if b.Target.Location == "json" && b.TargetType != "number" && b.TargetType != "string" || b.Target.Location != "json" && b.TargetType != "" {
				return nil, errData
			}
			seen[b.Target] = true
			if r.wanted[b.ProducerStep] == nil {
				r.wanted[b.ProducerStep] = make(map[model.ValueRef]bool)
			}
			r.wanted[b.ProducerStep][b.Source] = r.wanted[b.ProducerStep][b.Source] || b.TargetType == "number"
		}
	}
	return r, nil
}

func validSource(ref model.ValueRef) bool {
	if ref.Prefix != "" {
		return false
	}
	switch ref.Location {
	case "json":
		return ref.Index == 0 && strings.HasPrefix(ref.Key, "/")
	case "location":
		return ref.Key == "" && ref.Index > 0 && ref.Index < maxScalars
	case "header":
		return ref.Index == 0 && (strings.EqualFold(ref.Key, "X-CSRF-Token") || strings.EqualFold(ref.Key, "X-XSRF-Token") || strings.EqualFold(ref.Key, "X-Auth-Token"))
	}
	return false
}

func validTarget(ref model.ValueRef) bool {
	switch ref.Location {
	case "json", "query", "form":
		return ref.Prefix == "" && ref.Index == 0 && (ref.Location != "json" || strings.HasPrefix(ref.Key, "/"))
	case "path":
		return ref.Prefix == "" && ref.Key == "" && ref.Index > 0 && ref.Index < maxScalars
	case "header":
		if ref.Index != 0 {
			return false
		}
		if strings.EqualFold(ref.Key, "Authorization") {
			return ref.Prefix == "Bearer "
		}
		return ref.Prefix == "" && (strings.EqualFold(ref.Key, "X-CSRF-Token") || strings.EqualFold(ref.Key, "X-XSRF-Token") || strings.EqualFold(ref.Key, "X-Auth-Token") || strings.EqualFold(ref.Key, "X-API-Key"))
	}
	return false
}

// Failed/repeated producers invalidate their previous value rather than reusing stale state.
func (r *Runtime) Capture(step string, response model.ResponseData) {
	r.seen[step] = true
	delete(r.live, step)
	wanted := r.wanted[step]
	if len(wanted) == 0 || response.Status < 200 || response.Status >= 300 || response.BodyTruncated {
		return
	}
	values := make(map[model.ValueRef]scalar)
	var fields []scalar
	if body, err := decodeBody(response.BodyB64, false); err == nil && isJSON(response.Headers) {
		fields, _ = jsonScalars(body)
	}
	for ref := range wanted {
		switch ref.Location {
		case "json":
			for _, s := range fields {
				if s.ref == ref.Key && usableFresh(s.value) {
					values[ref] = s
					break
				}
			}
		case "header":
			if v, ok := singleHeader(response.Headers, ref.Key); ok && usableFresh(v) {
				values[ref] = scalar{value: v}
			}
		case "location":
			if raw, ok := singleHeader(response.Headers, "Location"); ok {
				if u, err := url.Parse(raw); err == nil && !u.IsAbs() && u.Host == "" && strings.HasPrefix(u.Path, "/") && u.RawQuery == "" && u.Fragment == "" {
					parts := strings.Split(u.EscapedPath(), "/")
					if ref.Index < len(parts) {
						if v, err := url.PathUnescape(parts[ref.Index]); err == nil && usableFresh(v) {
							values[ref] = scalar{value: v}
						}
					}
				}
			}
		}
	}
	r.live[step] = values
}

// A successful status alone does not prove that a producer returned its promised values.
func (r *Runtime) ProducerReady(step string) bool {
	for ref, numeric := range r.wanted[step] {
		if value, ok := r.live[step][ref]; !ok || numeric && !value.number {
			return false
		}
	}
	return true
}

type edit struct {
	start, end int
	text       string
}

// Replace ranges from right to left without normalizing JSON, forms, or query syntax.
func patch(raw string, edits []edit) (string, error) {
	sort.Slice(edits, func(i, j int) bool { return edits[i].start > edits[j].start })
	last := len(raw)
	for _, e := range edits {
		if e.start < 0 || e.end < e.start || e.end > last || len(raw)-(e.end-e.start)+len(e.text) > maxBody {
			return "", errData
		}
		raw = raw[:e.start] + e.text + raw[e.end:]
		last = e.start
	}
	return raw, nil
}

// Apply refreshes only fields whose recorded scalar was left intact by mutators.
// Invalid/malformed target fields remain the original intentional probe bytes.
func (r *Runtime) Apply(ex *model.Exchange) error {
	if ex.ReplayState == nil || len(ex.ReplayState.Bindings) == 0 {
		return nil
	}
	current := make(map[model.ValueRef]scalar)
	for _, v := range requestValues(ex.Request) {
		current[v.ref] = v.scalar
	}
	edits := make(map[string][]edit)
	paths := strings.Split(ex.Request.Path, "/")
	for _, b := range ex.ReplayState.Bindings {
		s, ok := current[b.Target]
		if !ok || s.value != b.RecordedValue {
			continue
		}
		if b.Target.Location == "json" && (s.number != (b.TargetType == "number")) {
			continue
		}
		fresh, ok := r.live[b.ProducerStep][b.Source]
		if !ok {
			// Only a producer deliberately absent from the executed prefix may be bypassed.
			if b.AllowMissing && !r.seen[b.ProducerStep] {
				continue
			}
			return ErrUnresolved
		}
		switch b.Target.Location {
		case "json":
			var raw []byte
			if s.number {
				// Never silently turn a numeric consumer into a JSON string.
				if !fresh.number {
					return errData
				}
				raw = []byte(fresh.value)
			} else {
				raw, _ = json.Marshal(fresh.value)
			}
			edits["body"] = append(edits["body"], edit{s.start, s.end, string(raw)})
		case "query", "form":
			where := "query"
			if b.Target.Location == "form" {
				where = "body"
			}
			edits[where] = append(edits[where], edit{s.start, s.end, url.QueryEscape(fresh.value)})
		case "path":
			// Keep response data in a single path segment, including '/' and '?'.
			if fresh.value == "." || fresh.value == ".." {
				return errData
			}
			paths[b.Target.Index] = url.PathEscape(fresh.value)
		case "header":
			if strings.ContainsAny(fresh.value, "\r\n\x00") {
				return errData
			}
			ex.Request.Headers[b.Target.Key] = []string{b.Target.Prefix + fresh.value}
		}
	}
	if len(edits["query"]) > 0 {
		updated, err := patch(ex.Request.Query, edits["query"])
		if err != nil {
			return err
		}
		ex.Request.Query = updated
	}
	if len(edits["body"]) > 0 {
		body, err := decodeBody(ex.Request.BodyB64, ex.Request.BodyTruncated)
		if err != nil {
			return err
		}
		updated, err := patch(string(body), edits["body"])
		if err != nil {
			return err
		}
		ex.Request.BodyB64 = base64.StdEncoding.EncodeToString([]byte(updated))
	}
	updatedPath := strings.Join(paths, "/")
	if len(updatedPath) > maxBody {
		return errData
	}
	ex.Request.Path = updatedPath
	return nil
}
