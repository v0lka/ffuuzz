package triage

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"regexp"
	"strings"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

// Require an actual stack location or a diagnostic code plus an error line.
// A generic 500, mutation family or first path segment is insufficient.
var groupingFrames = []*regexp.Regexp{
	regexp.MustCompile(`(?m)^\s*at ([A-Za-z_$][\w.$<>]+)\([^\r\n)]*\)`),
	regexp.MustCompile(`(?m)^\s*File "([^"\r\n]+)", line [0-9]+, in ([A-Za-z_][\w.]*)`),
	regexp.MustCompile(`(?m)^([A-Za-z_][\w.\\]*Exception|[A-Za-z_][\w.]*Error):[^\r\n]{1,512}`),
}
var groupingCode = regexp.MustCompile(`(?i)\bSQLSTATE(?:\[|[ :=])+([0-9A-Z]{5})\]?[^\r\n]{0,512}`)
var groupingVolatile = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b|\b0x[0-9a-f]+\b|\b\d+\b`)
var groupingQuoted = regexp.MustCompile(`"[^"\r\n]*"|'[^'\r\n]*'`)

func groupingHash(text string) string {
	hash := sha256.Sum256([]byte(text))
	return hex.EncodeToString(hash[:])
}

// DiagnosticGrouping observes the complete triggering response before previews.
func DiagnosticGrouping(body []byte) *model.GroupingEvidence {
	if len(body) == 0 || len(body) > 64<<10 {
		return nil
	}
	text := string(body)
	var evidence []string
	// JSON error envelopes often encode stack lines as escaped string values.
	var object map[string]any
	if json.Unmarshal(body, &object) == nil {
		var visit func(map[string]any, int)
		visit = func(obj map[string]any, depth int) {
			if depth > 8 || len(text) > 128<<10 {
				return
			}
			for _, key := range []string{"stack", "trace", "error", "exception", "message"} {
				switch v := obj[key].(type) {
				case string:
					text += "\n" + v
				case map[string]any:
					visit(v, depth+1)
				}
			}
		}
		visit(object, 0)
	}
	frameFound := false
	for i, pattern := range groupingFrames {
		for _, frame := range pattern.FindAllString(text, 4) {
			if i < 2 {
				frameFound = true
			} else {
				frame = groupingQuoted.ReplaceAllString(frame, "<value>")
			}
			frame = groupingVolatile.ReplaceAllString(frame, "#")
			evidence = append(evidence, strings.Join(strings.Fields(frame), " "))
		}
	}
	codeFound := false
	if code := groupingCode.FindString(text); len(code) > 20 {
		// Keep quoted table/constraint identities; merging unrelated SQL errors
		// merely because they share a generic SQLSTATE would overstate evidence.
		codeFound = true
		evidence = append(evidence, groupingVolatile.ReplaceAllString(code, "#"))
	}
	if !frameFound && !codeFound {
		return nil
	}
	return &model.GroupingEvidence{Version: 1, Kind: "diagnostic_correlation", Fingerprint: groupingHash(strings.Join(evidence, "\n"))}
}

// Stable IDs survive regrouping and are isolated to a single target campaign.
func FindingGroupID(f model.Finding) string {
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(f.CampaignID+"|"+groupKey(f))).String()
}
