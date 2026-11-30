// Package stateful infers conservative dependencies inside one HTTP recording.
package stateful

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	MaxSteps     = 128
	MaxBindings  = 512
	MaxBodyBytes = 256 << 10
	maxBody      = MaxBodyBytes
	maxScalars   = 1024
	maxValue     = 4096
)

var errData = errors.New("stateful data is invalid or exceeds its limit")

// Retain scalar byte ranges so refreshing an ID preserves surrounding wire data.
type scalar struct {
	ref        string
	name       string
	value      string
	start, end int
	number     bool
}

// Reject ambiguous objects and bound both nesting and the total token count.
func jsonScalars(body []byte) ([]scalar, error) {
	if len(body) > maxBody || !utf8.Valid(body) {
		return nil, errData
	}
	d := json.NewDecoder(bytes.NewReader(body))
	d.UseNumber()
	var values []scalar
	nodes := 0
	var visit func(string, string, int) error
	visit = func(pointer, name string, depth int) error {
		nodes++
		if depth > 32 || nodes > maxScalars {
			return errData
		}
		start := int(d.InputOffset())
		tok, err := d.Token()
		if err != nil {
			return errData
		}
		switch v := tok.(type) {
		case json.Delim:
			switch v {
			case '{':
				seen := make(map[string]bool)
				for d.More() {
					key, err := d.Token()
					if err != nil {
						return errData
					}
					k, ok := key.(string)
					if !ok || seen[k] {
						return errData
					}
					seen[k] = true
					if err := visit(pointer+"/"+pointerPart(k), k, depth+1); err != nil {
						return err
					}
				}
				end, err := d.Token()
				if err != nil || end != json.Delim('}') {
					return errData
				}
			case '[':
				for i := 0; d.More(); i++ {
					if err := visit(pointer+"/"+strconv.Itoa(i), name, depth+1); err != nil {
						return err
					}
				}
				end, err := d.Token()
				if err != nil || end != json.Delim(']') {
					return errData
				}
			default:
				return errData
			}
		case string, json.Number:
			// InputOffset begins before the separator preceding this value.
			for start < len(body) && strings.ContainsRune(" \t\r\n:,", rune(body[start])) {
				start++
			}
			s := scalar{ref: pointer, name: name, start: start, end: int(d.InputOffset())}
			if n, ok := v.(json.Number); ok {
				s.value, s.number = string(n), true
			} else {
				s.value = v.(string)
			}
			values = append(values, s)
		}
		return nil
	}
	if err := visit("", "", 0); err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, errData
	}
	return values, nil
}

// Escape object keys according to RFC 6901, including literal '~' and '/'.
func pointerPart(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}
