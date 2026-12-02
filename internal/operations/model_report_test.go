package operations

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

// Local report paths remain useful, while model exports omit literal route values.
func TestModelCampaignReportUsesSeparatePreRenderProjection(t *testing.T) {
	snapshot := operationReportSnapshot()
	snapshot.Findings[0].Endpoint = "https://example.test/reset/PRIVATE_PATH_TOKEN"
	run := uuid.NewString()
	snapshot.Findings[0].RunID = strings.ToUpper(run)
	s := NewEphemeral(Config{Reports: reportStoreFunc(func(context.Context, string) (*model.CampaignReportSnapshot, error) { return &snapshot, nil })})
	defer func() { _ = s.Close(context.Background()) }()
	in := CampaignReportInput{CampaignID: snapshot.Campaign.ID, Options: findingreport.CampaignOptions{Format: "json"}}
	local, err := s.CampaignReport(context.Background(), in)
	if err != nil || !strings.Contains(local.Content, "PRIVATE_PATH_TOKEN") {
		t.Fatal("local endpoint detail was unexpectedly removed", err)
	}
	for _, format := range []string{"json", "html", "csv", "markdown", "pdf"} {
		in.Options.Format = format
		out, err := s.CampaignReportForModel(context.Background(), in)
		if err != nil || !out.Redacted {
			t.Fatal(format, err)
		}
		if format != "pdf" && (strings.Contains(out.Content, "PRIVATE_PATH_TOKEN") || !strings.Contains(out.Content, run)) {
			t.Fatal("model export leaked a path or lost the initial run", format)
		}
		if format == "json" {
			var report findingreport.CampaignDocument
			if err := json.Unmarshal([]byte(out.Content), &report); err != nil || (*report.Findings)[0].RunID != run || (*report.Findings)[0].Endpoint != "/[segment]/[segment]" {
				t.Fatal("model projection is invalid", err)
			}
		}
		if _, err := out.ContentBytes(); err != nil {
			t.Fatal("model projection damaged the rendered file", err)
		}
	}
	// Even trusted caller flags cannot grant a model-facing export raw access.
	in.AllowRawArtifacts, in.Options.ArtifactMode = true, "raw"
	if _, err := s.CampaignReportForModel(context.Background(), in); PublicError(err).Code != "RAW_REPORT_UNAVAILABLE" {
		t.Fatal("model report accepted a local raw-access flag", err)
	}
	if snapshot.Findings[0].Endpoint != "https://example.test/reset/PRIVATE_PATH_TOKEN" || snapshot.Findings[0].RunID != strings.ToUpper(run) {
		t.Fatal("projection modified the storage snapshot")
	}
}
