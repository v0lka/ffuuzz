package anomaly

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"ffuuzz/internal/model"
)

type DiffDetector struct{}

var stackPatterns = []*regexp.Regexp{
	regexp.MustCompile(`Traceback \(most recent call last\):`),
	regexp.MustCompile(`(?m)^goroutine [0-9]+ \[|^panic: `),
	regexp.MustCompile(`(?m)^\s+at [A-Za-z_$][\w.$]+\([^\n]{1,160}\.java:[0-9]+\)`),
	regexp.MustCompile(`(?m)^\s+at [^\n]{1,160} in [^\n]{1,160}:line [0-9]+`),
}

func (*DiffDetector) Detect(ex model.Exchange, r model.ExchangeResult, b *BaselineEntry, c model.AnomalyConfig) []AnomalyHit {
	if !c.DetectDiff || !CompleteResponse(r) || !ready(b) || len(r.RespBody) > maxCompareBody {
		return nil
	}
	var hits []AnomalyHit
	for _, re := range stackPatterns {
		loc := re.FindIndex(r.RespBody)
		if loc == nil {
			continue
		}
		seen := false
		for _, control := range b.Controls {
			seen = seen || re.Match(control.RespBody)
		}
		if !seen {
			hits = append(hits, formalHit(ex, r, model.FindingResponseDiff, ruleID("stack", re.String()), model.FindingDetails{StackTracePattern: re.String(), MatchOffset: loc[0], MatchSnippet: matchSnippet(r.RespBody, loc[0], loc[1])}))
		}
	}
	shape, ok := jsonShape(r.RespBody, c.DiffIgnoreJSONPaths)
	if !ok {
		return hits
	}
	controls := make([]map[string]string, 0, len(b.Controls))
	for _, control := range b.Controls {
		v, ok := jsonShape(control.RespBody, c.DiffIgnoreJSONPaths)
		if !ok {
			return hits
		}
		controls = append(controls, v)
	}
	keys := make([]string, 0, len(shape))
	for path := range shape {
		keys = append(keys, path)
	}
	sort.Strings(keys)
	for _, path := range keys {
		newKey, changed := true, true
		for _, control := range controls {
			old, present := control[path]
			newKey = newKey && !present
			changed = changed && present && novelJSONType(shape[path], old)
		}
		details := model.FindingDetails{}
		switch {
		case newKey:
			details.NewJSONKeys = []string{path}
		case changed:
			details.JSONTypeChanges = []string{path + ": " + controls[0][path] + " -> " + shape[path]}
		default:
			continue
		}
		kind := "new-key"
		if changed {
			kind = "type:" + shape[path]
		}
		hits = append(hits, formalHit(ex, r, model.FindingResponseDiff, ruleID("json:"+kind, path), details))
		if len(hits) >= 64 {
			break
		}
	}
	return hits
}

func novelJSONType(observed, baseline string) bool {
	for _, typ := range strings.Split(observed, "|") {
		found := false
		for _, old := range strings.Split(baseline, "|") {
			found = found || old == typ
		}
		if !found {
			return true
		}
	}
	return false
}

// jsonShape retains types and paths, ignoring scalar values. Arrays share a
// wildcard path; list length, object order and changing timestamps add no noise.
// Duplicate keys, trailing input, huge/deep documents are rejected explicitly.
func jsonShape(body []byte, ignored []string) (map[string]string, bool) {
	if len(body) == 0 || len(body) > 1<<20 {
		return nil, false
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	sets := map[string]map[string]bool{}
	nodes := 0
	var walk func(string, int) error
	walk = func(path string, depth int) error {
		if len(path) > 2048 {
			return fmt.Errorf("JSON path limit")
		}
		nodes++
		if nodes > 4096 || depth > 64 {
			return fmt.Errorf("JSON comparison limit")
		}
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		kind := "null"
		switch v := tok.(type) {
		case json.Delim:
			switch v {
			case '{':
				kind = "object"
			case '[':
				kind = "array"
			default:
				return fmt.Errorf("unexpected closing token")
			}
		case string:
			kind = "string"
		case bool:
			kind = "boolean"
		case json.Number:
			kind = "number"
		}
		skip := false
		for _, prefix := range ignored {
			if path == prefix || strings.HasPrefix(path, prefix+"/") {
				skip = true
				break
			}
		}
		if !skip {
			if sets[path] == nil {
				sets[path] = map[string]bool{}
			}
			sets[path][kind] = true
		}
		if delim, ok := tok.(json.Delim); ok {
			seen := map[string]bool{}
			for dec.More() {
				child := path + "/*"
				if delim == '{' {
					key, err := dec.Token()
					if err != nil {
						return err
					}
					name, ok := key.(string)
					if !ok || seen[name] {
						return fmt.Errorf("duplicate JSON key")
					}
					seen[name] = true
					child = path + "/" + strings.ReplaceAll(strings.ReplaceAll(name, "~", "~0"), "/", "~1")
				}
				if err := walk(child, depth+1); err != nil {
					return err
				}
			}
			end, err := dec.Token()
			if err != nil {
				return err
			}
			want := json.Delim('}')
			if delim == '[' {
				want = ']'
			}
			if end != want {
				return fmt.Errorf("unclosed JSON")
			}
		}
		return nil
	}
	if walk("", 0) != nil {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	shape := map[string]string{}
	for path, types := range sets {
		list := make([]string, 0, len(types))
		for typ := range types {
			list = append(list, typ)
		}
		sort.Strings(list)
		shape[path] = strings.Join(list, "|")
	}
	return shape, true
}
