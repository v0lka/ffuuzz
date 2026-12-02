package findingreport

import (
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

func TestRenderEscapesHTMLAndSpreadsheetFormula(t *testing.T) {
	r := Report{SchemaVersion: 1, Entries: []Entry{{Finding: model.Finding{ID: "id", Endpoint: "=1+1<script>alert(1)</script>", Method: "GET"}, EvidenceState: "available", Artifact: &model.ArtifactPayload{FindingID: "artifact-marker"}}}, Redacted: true}
	h, err := Render(r, "html")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(h.Content, "<script>") {
		t.Fatal(h.Content)
	}
	if !strings.Contains(h.Content, "&lt;script&gt;") {
		t.Fatal(h.Content)
	}
	c, err := Render(r, "csv")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(c.Content, "'=1+1") {
		t.Fatal(c.Content)
	}
	for _, format := range []string{"json", "markdown"} {
		out, err := Render(r, format)
		if err != nil || !out.Redacted || out.Content == "" {
			t.Fatal(out, err)
		}
		if !strings.Contains(out.Content, "artifact-marker") {
			t.Fatal("artifact omitted", format)
		}
	}
	if !strings.Contains(h.Content, "artifact-marker") || !strings.Contains(c.Content, "artifact-marker") {
		t.Fatal("artifact omitted from HTML/CSV")
	}
}

// The document itself retains partial state when no further cursor is usable.
func TestPreviewFormatsExposeIncompleteWithoutContinuation(t *testing.T) {
	r := Report{SchemaVersion: 1, Redacted: true, Partial: true, Entries: []Entry{{Finding: model.Finding{ID: "finding"}}}}
	for _, format := range []string{"json", "csv", "html", "markdown"} {
		out, err := Render(r, format)
		if err != nil || !out.Partial || out.NextOffset != nil {
			t.Fatal("export envelope lost incompleteness", format, err)
		}
		switch format {
		case "json":
			if !strings.Contains(out.Content, `"partial": true`) {
				t.Fatal("JSON document lost partial state")
			}
		case "csv":
			if !strings.Contains(out.Content, "preview_partial,next_offset") || !strings.Contains(out.Content, ",true,") {
				t.Fatal("CSV document lost partial state")
			}
		default:
			if !strings.Contains(out.Content, "Partial preview.") || !strings.Contains(out.Content, "Narrow the filters") {
				t.Fatal("human report lost partial state", format)
			}
		}
	}
	complete, err := Render(Report{SchemaVersion: 1, Redacted: true}, "markdown")
	if err != nil || complete.Partial || strings.Contains(complete.Content, "Partial preview") {
		t.Fatal("complete preview marked incomplete", err)
	}
	completeCSV, err := Render(Report{SchemaVersion: 1, Redacted: true}, "csv")
	if err != nil || strings.Contains(completeCSV.Content, "preview_partial") {
		t.Fatal("complete CSV columns changed", err)
	}
}
