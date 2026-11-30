package triage

import (
	"bytes"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"sort"
	"strings"

	"ffuuzz/internal/model"
)

type byteCut struct{ start, end int }

func formCuts(raw []byte) []byteCut {
	if len(raw) == 0 || len(raw) > 1<<20 {
		return nil
	}
	parts := bytes.Split(raw, []byte("&"))
	if len(parts) > 4096 {
		return nil
	}
	var out []byteCut
	start := 0
	for i, part := range parts {
		end := start + len(part)
		cut := byteCut{start, end}
		if i < len(parts)-1 {
			cut.end++
		} else if i > 0 {
			cut.start--
		}
		out = append(out, cut)
		start = end + 1
	}
	return out
}

func bodyCuts(raw []byte, req model.RequestData) []byteCut {
	if len(raw) == 0 || len(raw) > 1<<20 {
		return nil
	}
	ct := GetContentType(req)
	var cuts []byteCut
	switch {
	case strings.Contains(ct, "json"):
		cuts = jsonCuts(raw)
	case ct == "application/x-www-form-urlencoded":
		cuts = formCuts(raw)
	case strings.Contains(ct, "xml"):
		cuts = xmlCuts(raw)
	case ct == "multipart/form-data":
		_, params, err := mime.ParseMediaType(requestContentType(req))
		if err == nil {
			cuts = multipartCuts(raw, params["boundary"])
		}
	}
	// Try the largest removable unit first; stable order makes searches repeatable.
	sort.SliceStable(cuts, func(i, j int) bool { return cuts[i].end-cuts[i].start > cuts[j].end-cuts[j].start })
	return cuts
}

// JSON tokens identify exact byte spans. Duplicate members, excessive depth and
// excessive node counts are rejected instead of silently changing their meaning.
func jsonCuts(raw []byte) []byteCut {
	if !json.Valid(raw) {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	nodes := 0
	var cuts []byteCut
	var value func(int) (byteCut, error)
	value = func(depth int) (byteCut, error) {
		nodes++
		if nodes > 4096 || depth > 32 {
			return byteCut{}, fmt.Errorf("JSON reduction limit")
		}
		start := int(d.InputOffset())
		for start < len(raw) && (raw[start] == ' ' || raw[start] == '\n' || raw[start] == '\r' || raw[start] == '\t' || raw[start] == ',' || raw[start] == ':') {
			start++
		}
		tok, err := d.Token()
		if err != nil {
			return byteCut{}, err
		}
		if delim, ok := tok.(json.Delim); ok && (delim == '{' || delim == '[') {
			var members []byteCut
			seen := map[string]bool{}
			for d.More() {
				memberStart := int(d.InputOffset())
				for memberStart < len(raw) && (raw[memberStart] == ' ' || raw[memberStart] == '\n' || raw[memberStart] == '\r' || raw[memberStart] == '\t' || raw[memberStart] == ',') {
					memberStart++
				}
				if delim == '{' {
					key, e := d.Token()
					if e != nil {
						return byteCut{}, e
					}
					name, ok := key.(string)
					if !ok || seen[name] {
						return byteCut{}, fmt.Errorf("ambiguous JSON object")
					}
					seen[name] = true
				}
				child, e := value(depth + 1)
				if e != nil {
					return byteCut{}, e
				}
				members = append(members, byteCut{memberStart, child.end})
			}
			if _, err = d.Token(); err != nil {
				return byteCut{}, err
			}
			for i, m := range members {
				if i < len(members)-1 {
					m.end = members[i+1].start
				} else if i > 0 {
					m.start = members[i-1].end
				}
				cuts = append(cuts, m)
			}
		}
		return byteCut{start, int(d.InputOffset())}, nil
	}
	if _, err := value(0); err != nil {
		return nil
	}
	return cuts
}

// RawToken preserves namespaces, attributes, processing instructions and exact
// encoding. A reduction removes a complete non-root element, never rebuilds XML.
func xmlCuts(raw []byte) []byteCut {
	d := xml.NewDecoder(bytes.NewReader(raw))
	type element struct {
		name  xml.Name
		start int
	}
	var stack []element
	var cuts []byteCut
	root, nodes := 0, 0
	for {
		start := int(d.InputOffset())
		tok, err := d.RawToken()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil
		}
		nodes++
		if nodes > 4096 || len(stack) > 64 {
			return nil
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if len(stack) == 0 {
				root++
				if root > 1 {
					return nil
				}
			}
			stack = append(stack, element{t.Name, start})
		case xml.EndElement:
			if len(stack) == 0 || stack[len(stack)-1].name != t.Name {
				return nil
			}
			e := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if len(stack) > 0 {
				cuts = append(cuts, byteCut{e.start, int(d.InputOffset())})
			}
		case xml.CharData:
			if len(stack) == 0 && len(bytes.TrimSpace(t)) > 0 {
				return nil
			}
		}
	}
	if len(stack) != 0 || root != 1 {
		return nil
	}
	return cuts
}

// Remove whole raw MIME parts; filenames, repeated names, binary content and
// per-part headers of all retained parts remain byte-for-byte intact.
func multipartCuts(raw []byte, boundary string) []byteCut {
	if boundary == "" || len(boundary) > 70 {
		return nil
	}
	mr := multipart.NewReader(bytes.NewReader(raw), boundary)
	count := 0
	for {
		part, err := mr.NextRawPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil
		}
		count++
		if count > 4096 {
			return nil
		}
		if _, err = io.Copy(io.Discard, part); err != nil {
			return nil
		}
		if err = part.Close(); err != nil {
			return nil
		}
	}
	marker := []byte("--" + boundary)
	var starts []int
	closing := -1
	for pos := 0; pos < len(raw); {
		rel := bytes.Index(raw[pos:], marker)
		if rel < 0 {
			break
		}
		at := pos + rel
		pos = at + len(marker)
		if at != 0 && (at < 2 || !bytes.Equal(raw[at-2:at], []byte("\r\n"))) {
			continue
		}
		suffix := raw[pos:]
		if bytes.HasPrefix(suffix, []byte("--")) {
			closing = at
			break
		}
		if bytes.HasPrefix(suffix, []byte("\r\n")) {
			starts = append(starts, at)
		}
	}
	if closing < 0 || len(starts) != count {
		return nil
	}
	var cuts []byteCut
	for i, start := range starts {
		end := closing
		if i+1 < len(starts) {
			end = starts[i+1]
		}
		cuts = append(cuts, byteCut{start, end})
	}
	return cuts
}
