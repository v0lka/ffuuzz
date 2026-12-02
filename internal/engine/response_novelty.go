package engine

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"
)

const maxNoveltyBody = 64 << 10
const maxSeedNovelty = 128

// Normalize changing identifiers before rewarding an error response.
var noveltyVolatile = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b|\b0x[0-9a-f]+\b|\b[0-9a-f]{16,}\b|\b\d+(?:\.\d+)*\b`)
var noveltyQuoted = regexp.MustCompile(`"[^"\r\n]*"|'[^'\r\n]*'`)

// Shape fingerprints keep JSON keys/types and discard values and array lengths.
// Reject incomplete or expensive documents instead of rewarding a partial shape.
func responseShape(body []byte) string {
	if len(body) == 0 || len(body) > maxNoveltyBody || !utf8.Valid(body) {
		return ""
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil || decoder.Decode(new(any)) != io.EOF {
		return ""
	}
	nodes := 0
	var shape func(any, int) (string, bool)
	shape = func(v any, depth int) (string, bool) {
		nodes++
		if nodes > 1024 || depth > 32 {
			return "", false
		}
		switch v := v.(type) {
		case map[string]any:
			keys := make([]string, 0, len(v))
			for key := range v {
				if len(key) > 256 {
					return "", false
				}
				keys = append(keys, key)
			}
			sort.Strings(keys)
			parts := make([]string, 0, len(keys))
			for _, key := range keys {
				child, ok := shape(v[key], depth+1)
				if !ok {
					return "", false
				}
				name, _ := json.Marshal(key)
				parts = append(parts, string(name)+":"+child)
			}
			return "{" + strings.Join(parts, ",") + "}", true
		case []any:
			seen := map[string]bool{}
			for _, item := range v {
				child, ok := shape(item, depth+1)
				if !ok {
					return "", false
				}
				seen[child] = true
			}
			items := make([]string, 0, len(seen))
			for child := range seen {
				items = append(items, child)
			}
			sort.Strings(items)
			return "[" + strings.Join(items, "|") + "]", true
		case string:
			return "string", true
		case json.Number:
			return "number", true
		case bool:
			return "boolean", true
		case nil:
			return "null", true
		default:
			return "", false
		}
	}
	text, ok := shape(value, 0)
	if !ok || len(text) > 32<<10 {
		return ""
	}
	return noveltyDigest(text)
}

func noveltyDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:16])
}

// RecordObservation receives only complete primary responses, never controls.
// Scope novelty to the original endpoint so unrelated session steps cannot hide it.
func (t *SeedInterestTracker) RecordObservation(seedID, endpoint string, status int, body []byte) float64 {
	if status < 100 || status > 599 {
		return 0
	}
	shape := responseShape(body)
	errorSig := ""
	if status >= 400 && len(body) <= maxNoveltyBody {
		errorSig = errorSignature(string(body))
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	stats := t.ensureSeed(seedID)
	var increment float64
	if _, exists := stats.statusCodes[status]; !exists {
		stats.statusCodes[status] = 1
		increment += 2
	}
	for i, sig := range []string{shape, errorSig} {
		if sig == "" {
			continue
		}
		key := noveltyDigest(fmt.Sprintf("%d|%s|%s", i, endpoint, sig))
		set := stats.shapeSigs
		reward := 1.0
		if i == 1 {
			set, reward = stats.errorSigs, 3
		}
		if _, exists := set[key]; !exists && len(set) < maxSeedNovelty {
			set[key] = 1
			increment += reward
		}
	}
	stats.interest = min(64, stats.interest+increment)
	return increment
}
