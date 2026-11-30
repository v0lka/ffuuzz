package cli

import (
	"encoding/json"
	"reflect"
	"testing"

	"ffuuzz/internal/autopilot/contract"
)

// These HTTP fixtures have zero or one finding and request the whole page.
// The public manifest retains all metadata but omits the full evidence body.
// A decoded json.RawMessage holds JSON null as bytes, rather than a nil slice.
func autopilotHTTPFixtureManifestMatches(page []contract.ReportFinding, total int, source []contract.ReportFinding) bool {
	if page == nil || total != len(source) || len(page) != len(source) {
		return false
	}
	expected := make([]contract.ReportFinding, len(source))
	copy(expected, source)
	for i := range expected {
		expected[i].Evidence = json.RawMessage("null")
	}
	return reflect.DeepEqual(page, expected)
}

func TestAutopilotHTTPFixtureManifestPreservesMetadataAndOmitsEvidence(t *testing.T) {
	source := contract.ReportFinding{
		FindingRef: "finding", RunRefs: []string{"run"}, Type: "server_error",
		Status: "new", Severity: "medium", EvidenceRef: "evidence", EvidenceState: "ready",
		Evidence: json.RawMessage(`{"status":500}`),
	}
	redacted := source
	redacted.Evidence = json.RawMessage("null")
	for _, tc := range []struct {
		name   string
		change func(*contract.ReportFinding)
		want   bool
	}{
		{"valid projection", func(*contract.ReportFinding) {}, true},
		{"changed identity", func(f *contract.ReportFinding) { f.FindingRef = "other" }, false},
		{"changed classification", func(f *contract.ReportFinding) { f.Severity = "high" }, false},
		{"lost evidence reference", func(f *contract.ReportFinding) { f.EvidenceRef = "" }, false},
		{"leaked evidence body", func(f *contract.ReportFinding) { f.Evidence = source.Evidence }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page := redacted
			tc.change(&page)
			if got := autopilotHTTPFixtureManifestMatches([]contract.ReportFinding{page}, 1, []contract.ReportFinding{source}); got != tc.want {
				t.Fatalf("manifest match=%t, want %t", got, tc.want)
			}
		})
	}
	if autopilotHTTPFixtureManifestMatches([]contract.ReportFinding{redacted}, 0, []contract.ReportFinding{source}) || autopilotHTTPFixtureManifestMatches([]contract.ReportFinding{}, 1, []contract.ReportFinding{source}) {
		t.Fatal("manifest accepted an incorrect count or omitted finding")
	}
	if !autopilotHTTPFixtureManifestMatches([]contract.ReportFinding{}, 0, nil) || autopilotHTTPFixtureManifestMatches(nil, 0, nil) {
		t.Fatal("empty complete manifest must be an available empty array")
	}
	if string(source.Evidence) != `{"status":500}` {
		t.Fatal("comparison changed immutable source evidence")
	}
}
