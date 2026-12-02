package findingreport

import (
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

// Report fixtures model metadata only; rendering never requires artifact files.
func reportSnapshot(n int) model.CampaignReportSnapshot {
	now := time.Now().UTC()
	s := model.CampaignReportSnapshot{AsOf: now, Campaign: model.CampaignReportInfo{ID: uuid.NewString(), Name: `<script>alert(1)</script>`, Status: model.CampaignRunning, TestsDone: 123, FindingsTotal: 1}}
	for range n {
		s.Findings = append(s.Findings, model.CampaignReportFinding{ID: uuid.NewString(), Type: "SERVER_ERROR", Status: "CONFIRMED", Severity: "HIGH", Endpoint: "/<img src=x onerror=alert(1)>", Method: "POST", EvidenceState: "PENDING", ReproduceStatus: "NOT_REPRODUCED"})
	}
	return s
}

func TestCampaignReportCompleteSectionsAndProvenance(t *testing.T) {
	s := reportSnapshot(137)
	// Mixed histories retain available run identities without inventing legacy ones.
	s.Findings[0].RunID = uuid.NewString()
	out, err := RenderCampaign(context.Background(), s, CampaignOptions{Format: "json"})
	if err != nil {
		t.Fatal(err)
	}
	var d CampaignDocument
	if err := json.Unmarshal([]byte(out.Content), &d); err != nil {
		t.Fatal(err)
	}
	if len(*d.Findings) != 137 || len(*d.Reproduction) != 137 || len(*d.Evidence) != 137 || d.Summary.Total != 137 || d.Summary.BySeverity["HIGH"] != 137 {
		t.Fatal("report was paginated or counts disagree")
	}
	if (*d.Findings)[0].RunID != s.Findings[0].RunID || (*d.Findings)[1].RunID != "" {
		t.Fatal("initial run identity was dropped or invented")
	}
	if !d.Interim || d.Campaign.FindingsTotal != 1 || !d.AsOf.Equal(s.AsOf) || !d.Redacted || d.Scope != "all_findings_at_snapshot" {
		t.Fatal("snapshot provenance or recorded counter changed")
	}
	for _, e := range *d.Evidence {
		if e.FileVerified || e.ReceiptState != "PENDING" {
			t.Fatal("receipt was misrepresented as verified evidence")
		}
	}
	// CSV keeps one record per finding rather than a single oversized array cell.
	flat, err := RenderCampaign(context.Background(), s, CampaignOptions{Format: "csv"})
	if err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(strings.NewReader(flat.Content)).ReadAll()
	if err != nil || len(rows) != 3+3*137 {
		t.Fatalf("incomplete CSV: %v, %d rows", err, len(rows))
	}
	s.Campaign.Status = model.CampaignFinished
	out, err = RenderCampaign(context.Background(), s, CampaignOptions{Format: "json", Preset: "executive"})
	if err != nil || strings.Contains(out.Content, `"endpoint"`) || strings.Contains(out.Content, `"file_verified"`) || !strings.Contains(out.Content, `"interim": false`) {
		t.Fatalf("executive preset: %v", err)
	}
}

func TestCampaignReportEmptyAndSelectedSections(t *testing.T) {
	s := reportSnapshot(0)
	out, err := RenderCampaign(context.Background(), s, CampaignOptions{Format: "json", Sections: []string{"evidence", "findings"}})
	if err != nil {
		t.Fatal(err)
	}
	var d map[string]json.RawMessage
	if err := json.Unmarshal([]byte(out.Content), &d); err != nil {
		t.Fatal(err)
	}
	if string(d["findings"]) != "[]" || string(d["evidence"]) != "[]" || d["summary"] != nil || d["reproduction"] != nil {
		t.Fatal("selected empty sections or omitted sections are ambiguous")
	}
	for _, options := range []CampaignOptions{{Format: "rtf"}, {Preset: "{{exec}}"}, {Sections: []string{}}, {Sections: []string{"summary", "summary"}}, {Sections: []string{"config"}}} {
		if _, err := RenderCampaign(context.Background(), s, options); err == nil {
			t.Fatalf("accepted invalid report options: %+v", options)
		}
	}
}

func TestCampaignReportFormatsEscapeUntrustedMetadata(t *testing.T) {
	s := reportSnapshot(1)
	for _, format := range []string{"html", "markdown", "csv", "json"} {
		out, err := RenderCampaign(context.Background(), s, CampaignOptions{Format: format, Sections: []string{"evidence", "findings", "summary"}})
		if err != nil || out.NextOffset != nil || !out.Redacted {
			t.Fatalf("%s: %v", format, err)
		}
		if strings.Contains(out.Content, "<script>") || strings.Contains(out.Content, "<img src=x") {
			t.Fatalf("%s permits active markup", format)
		}
		if format == "csv" {
			rows, err := csv.NewReader(strings.NewReader(out.Content)).ReadAll()
			if err != nil || len(rows) != 5 || len(rows[0]) != 3 || rows[2][0] != "evidence" || !json.Valid([]byte(rows[1][2])) {
				t.Fatalf("invalid section CSV: %v", err)
			}
		}
	}
}

func TestCampaignReportBudgetAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := RenderCampaign(ctx, reportSnapshot(0), CampaignOptions{}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation ignored: %v", err)
	}
	w := &reportWriter{ctx: context.Background()}
	if _, err := w.Write(make([]byte, MaxCampaignReportBytes)); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write([]byte("x")); !errors.Is(err, model.ErrReportLimit) || w.buffer.Len() != MaxCampaignReportBytes {
		t.Fatal("writer returned a successful oversized report")
	}
	// HTML escaping can expand a valid snapshot beyond its final output budget.
	s := reportSnapshot(model.MaxReportFindings)
	for i := range s.Findings {
		s.Findings[i].Endpoint = strings.Repeat("<", 2048)
	}
	if out, err := RenderCampaign(context.Background(), s, CampaignOptions{Format: "html"}); !errors.Is(err, model.ErrReportLimit) || out != nil {
		t.Fatalf("render limit not enforced: %v", err)
	}
}

// Reports use the stored active-run build, never a current-process substitute.
func TestCampaignReportUsesHistoricalBuild(t *testing.T) {
	snapshot := reportSnapshot(0)
	hash := strings.Repeat("a", 64)
	snapshot.Build = &model.BuildInfo{Release: "dev", GoVersion: "go1.27.2", SourceSHA256: hash}
	for _, format := range []string{"json", "csv", "markdown", "html", "pdf"} {
		out, err := RenderCampaign(context.Background(), snapshot, CampaignOptions{Format: format})
		if err != nil {
			t.Fatal(format, err)
		}
		if format != "pdf" && !strings.Contains(out.Content, hash) {
			t.Fatal("stored build omitted", format)
		}
	}
	snapshot.Build = nil
	out, err := RenderCampaign(context.Background(), snapshot, CampaignOptions{Format: "json"})
	if err != nil || strings.Contains(out.Content, "active_run_build") {
		t.Fatal("unknown build fabricated", err)
	}
}
