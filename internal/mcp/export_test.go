package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Real SDK round trips catch corruption that checking the renderer alone misses.
func TestSDKPreservesRenderedExportPastGenericStringLimit(t *testing.T) {
	s, _, _, _ := fixture(t)
	want := `{"values":["` + strings.Repeat("safe report text ", 350) + `"]}`
	add(s, "test_long_export", "test", true, func(context.Context, struct{}) (any, error) {
		return &findingreport.Export{Format: "json", Content: want, Redacted: true}, nil
	})
	c := client(t, s)
	data := output(t, call(t, c, "test_long_export", struct{}{}))
	if data["content"] != want || !json.Valid([]byte(data["content"].(string))) {
		t.Fatal("MCP silently clipped rendered export")
	}
	add(s, "test_large_export", "test", true, func(context.Context, struct{}) (any, error) {
		return &findingreport.Export{Content: strings.Repeat("x", operations.MaxOutputBytes), Redacted: true}, nil
	})
	result := call(t, c, "test_large_export", struct{}{})
	if !result.IsError {
		t.Fatal("oversized export returned as successful partial file")
	}
	if _, err := marshalToolData(&findingreport.Export{Content: "secret", Redacted: false}); err == nil {
		t.Fatal("unredacted export bypassed sanitizer")
	}
	ordinary, err := marshalToolData(map[string]string{"token": "PRIVATE_TOKEN", "note": strings.Repeat("a", 3000)})
	if err != nil || strings.Contains(string(ordinary), "PRIVATE_TOKEN") || len(ordinary) > 2500 {
		t.Fatal("generic output sanitizer was bypassed")
	}
}

type mcpReportStore struct{ snapshot model.CampaignReportSnapshot }

func (s mcpReportStore) CampaignReportSnapshot(context.Context, string) (*model.CampaignReportSnapshot, error) {
	v := s.snapshot
	return &v, nil
}

func TestSDKCompleteCampaignReportAndPreset(t *testing.T) {
	id := uuid.NewString()
	snapshot := model.CampaignReportSnapshot{AsOf: time.Now().UTC(), Campaign: model.CampaignReportInfo{ID: id, Name: "SDK campaign", Status: model.CampaignRunning}}
	for range 125 {
		snapshot.Findings = append(snapshot.Findings, model.CampaignReportFinding{ID: uuid.NewString(), Type: "SERVER_ERROR", Status: "CONFIRMED", Severity: "HIGH", Endpoint: "https://user:PRIVATE_PASS@example.test/reset/PRIVATE_PATH_TOKEN?key=PRIVATE_QUERY", EvidenceState: "FAILED"})
	}
	service := operations.NewEphemeral(operations.Config{Reports: mcpReportStore{snapshot: snapshot}})
	defer func() { _ = service.Close(context.Background()) }()
	c := client(t, New(service))
	data := output(t, call(t, c, "export_campaign_report", operations.CampaignReportInput{CampaignID: id, Options: findingreport.CampaignOptions{Format: "json"}}))
	content := data["content"].(string)
	var d findingreport.CampaignDocument
	if err := json.Unmarshal([]byte(content), &d); err != nil || d.Findings == nil || len(*d.Findings) != 125 || d.Summary.Total != 125 || strings.Contains(content, "PRIVATE_") {
		t.Fatalf("invalid campaign report: %v", err)
	}
	data = output(t, call(t, c, "export_campaign_report", operations.CampaignReportInput{CampaignID: id, Options: findingreport.CampaignOptions{Format: "json", Preset: "executive"}}))
	if strings.Contains(data["content"].(string), `"endpoint"`) {
		t.Fatal("preset ignored over MCP")
	}
	if !call(t, c, "export_campaign_report", operations.CampaignReportInput{CampaignID: "bad"}).IsError {
		t.Fatal("MCP accepted invalid UUID")
	}
	// Untrusted tool arguments cannot grant REST-only access to private traffic.
	if !call(t, c, "export_campaign_report", map[string]any{
		"campaign_id": id, "allow_raw_artifacts": true,
		"options": map[string]any{"format": "json", "artifact_mode": "raw"},
	}).IsError {
		t.Fatal("MCP arguments bypassed raw report authorization")
	}
	// The report prompt uses aggregate counts from all 125 findings.
	prompt, err := c.GetPrompt(context.Background(), &sdk.GetPromptParams{Name: "report_generation", Arguments: map[string]string{"campaign_id": id}})
	if err != nil || len(prompt.Messages) != 1 {
		t.Fatalf("report prompt: %v", err)
	}
	text := prompt.Messages[0].Content.(*sdk.TextContent).Text
	if !strings.Contains(text, `\"total_findings\": 125`) || strings.Contains(text, "PRIVATE_") || !strings.Contains(text, "untrusted research data") {
		t.Fatal("report prompt is partial or exposes untrusted secrets")
	}
}

// A complete report can fit REST's budget while exceeding the MCP message budget.
func TestSDKCampaignReportRejectsOversizedMessageWithoutPartialContent(t *testing.T) {
	id := uuid.NewString()
	snapshot := model.CampaignReportSnapshot{AsOf: time.Now().UTC(), Campaign: model.CampaignReportInfo{ID: id, Status: model.CampaignFinished}}
	for range 600 {
		snapshot.Findings = append(snapshot.Findings, model.CampaignReportFinding{ID: uuid.NewString(), Endpoint: "/" + strings.Repeat("x", 900), Type: "SERVER_ERROR", Status: "CONFIRMED", Severity: "HIGH", EvidenceState: "READY"})
	}
	service := operations.NewEphemeral(operations.Config{Reports: mcpReportStore{snapshot: snapshot}})
	defer func() { _ = service.Close(context.Background()) }()
	in := operations.CampaignReportInput{CampaignID: id, Options: findingreport.CampaignOptions{Format: "json"}}
	full, err := service.CampaignReport(context.Background(), in)
	if err != nil || len(full.Content) <= operations.MaxOutputBytes {
		t.Fatalf("expected a valid larger REST report: %v", err)
	}
	c := client(t, New(service))
	r := call(t, c, "export_campaign_report", in)
	b, _ := json.Marshal(r)
	if !r.IsError || !strings.Contains(string(b), "OUTPUT_TOO_LARGE") || strings.Contains(string(b), snapshot.Findings[0].ID) {
		t.Fatal("MCP returned successful partial campaign content")
	}
}

// The real SDK must preserve a binary file, including bytes invalid as UTF-8.
func TestSDKCampaignPDFRoundTrip(t *testing.T) {
	id := uuid.NewString()
	snapshot := model.CampaignReportSnapshot{AsOf: time.Now().UTC(), Campaign: model.CampaignReportInfo{ID: id, Name: "Тест PDF", Status: model.CampaignFinished}}
	for range 137 {
		snapshot.Findings = append(snapshot.Findings, model.CampaignReportFinding{ID: uuid.NewString(), Endpoint: "https://user:PRIVATE_PASS@example.test/reset/PRIVATE_PATH_TOKEN?key=PRIVATE_QUERY", Type: "SERVER_ERROR", Status: "CONFIRMED", Severity: "HIGH", EvidenceState: "MISSING"})
	}
	service := operations.NewEphemeral(operations.Config{Reports: mcpReportStore{snapshot: snapshot}})
	defer func() { _ = service.Close(context.Background()) }()
	c := client(t, New(service))
	data := output(t, call(t, c, "export_campaign_report", operations.CampaignReportInput{CampaignID: id, Options: findingreport.CampaignOptions{Format: "pdf", Preset: "executive"}}))
	b, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	var out findingreport.Export
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	pdf, err := out.ContentBytes()
	if err != nil || out.Encoding != "base64" || out.MIMEType != "application/pdf" || len(out.Content) < 2048 || !bytes.HasPrefix(pdf, []byte("%PDF-")) || !bytes.HasSuffix(bytes.TrimSpace(pdf), []byte("%%EOF")) {
		t.Fatalf("SDK corrupts binary export: %v", err)
	}
}
