package findingreport

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

// Structural checks complement independent parser and visual acceptance outside Go.
func checkPDF(t *testing.T, data []byte) {
	t.Helper()
	if !bytes.HasPrefix(data, []byte("%PDF-1.7")) || !bytes.HasSuffix(bytes.TrimSpace(data), []byte("%%EOF")) {
		t.Fatal("invalid PDF envelope")
	}
	m := regexp.MustCompile(`startxref\s+(\d+)\s+%%EOF`).FindSubmatch(data)
	if len(m) != 2 {
		t.Fatal("missing PDF cross-reference offset")
	}
	offset, err := strconv.Atoi(string(m[1]))
	if err != nil || offset < 0 || offset >= len(data) || !bytes.HasPrefix(data[offset:], []byte("xref")) {
		t.Fatal("PDF offsets refer to a truncated or damaged document")
	}
	for _, active := range []string{"/JavaScript", "/Launch", "/URI", "/OpenAction", "/EmbeddedFiles", "/Annots"} {
		if bytes.Contains(data, []byte(active)) {
			t.Fatalf("active PDF content: %s", active)
		}
	}
}

func TestCampaignPDFCompleteBinaryEnvelope(t *testing.T) {
	s := reportSnapshot(137)
	s.Campaign.Name = "Проверка безопасности - отчёт"
	for i := range s.Findings {
		s.Findings[i].Endpoint = "/items/" + strings.Repeat("longsegment", 20) + fmt.Sprint(i)
	}
	for _, options := range []CampaignOptions{
		{Format: "pdf"}, {Format: "pdf", Preset: "executive"}, {Format: "pdf", Sections: []string{"evidence", "findings"}},
	} {
		out, err := RenderCampaign(context.Background(), s, options)
		if err != nil {
			t.Fatal(err)
		}
		if out.Encoding != "base64" || out.MIMEType != "application/pdf" || !out.Redacted || out.NextOffset != nil {
			t.Fatal("incorrect binary export contract")
		}
		data, err := out.ContentBytes()
		if err != nil {
			t.Fatal(err)
		}
		checkPDF(t, data)
		decoded, err := base64.StdEncoding.DecodeString(out.Content)
		if err != nil || !bytes.Equal(data, decoded) {
			t.Fatal("JSON transport changes PDF bytes")
		}
	}
}

func TestCampaignPDFWriterErrorsAndCancellation(t *testing.T) {
	options, _ := NormalizeCampaignOptions(CampaignOptions{Format: "pdf", Preset: "executive"})
	d, err := campaignDocument(context.Background(), reportSnapshot(0), options)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		writer io.Writer
		want   error
	}{
		{"failure", pdfFailWriter{}, io.ErrClosedPipe},
		{"short", pdfShortWriter{}, io.ErrShortWrite},
		{"size", &reportWriter{ctx: context.Background(), buffer: *bytes.NewBuffer(make([]byte, MaxCampaignReportBytes))}, model.ErrReportLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := renderCampaignPDF(context.Background(), tc.writer, d); !errors.Is(err, tc.want) {
				t.Fatalf("nested writer failure lost: %v", err)
			}
		})
	}
	ctx, cancel := context.WithCancel(context.Background())
	w := pdfCancelWriter{cancel: cancel}
	if err := renderCampaignPDF(ctx, w, d); !errors.Is(err, context.Canceled) {
		t.Fatalf("compile cancellation ignored: %v", err)
	}
	if _, err := RenderCampaign(ctx, reportSnapshot(0), options); !errors.Is(err, context.Canceled) {
		t.Fatalf("initial cancellation ignored: %v", err)
	}
}

type pdfFailWriter struct{}

func (pdfFailWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }

type pdfShortWriter struct{}

func (pdfShortWriter) Write(b []byte) (int, error) { return len(b) - 1, nil }

type pdfCancelWriter struct{ cancel context.CancelFunc }

func (w pdfCancelWriter) Write(b []byte) (int, error) { w.cancel(); return len(b), nil }

func TestCampaignPDFPageBudgetNeverReturnsPartialSuccess(t *testing.T) {
	s := reportSnapshot(model.MaxReportFindings)
	for i := range s.Findings {
		s.Findings[i].Endpoint = strings.Repeat("unbroken-long-path-", 100)
	}
	// Exercise the deterministic page bound independently of race instrumentation speed.
	out, err := RenderCampaign(context.Background(), s, CampaignOptions{Format: "pdf"})
	if !errors.Is(err, model.ErrReportLimit) || out != nil {
		t.Fatalf("page budget ignored: %v", err)
	}
}

func TestExportBinaryDecodingRejectsMalformedContent(t *testing.T) {
	for _, out := range []Export{
		{Format: "pdf", Content: "%PDF-1.7"},
		{Format: "pdf", MIMEType: "application/pdf", Encoding: "base64", Content: "%%%"},
		{Format: "pdf", MIMEType: "application/pdf", Encoding: "base64", Content: base64.StdEncoding.EncodeToString([]byte("not a PDF"))},
		{Format: "html", MIMEType: "text/html", Encoding: "base64", Content: "AAAA"},
		{Encoding: "other"},
		{Format: "pdf", MIMEType: "application/pdf", Encoding: "base64", Content: strings.Repeat("A", base64.StdEncoding.EncodedLen(MaxCampaignReportBytes)+4)},
	} {
		if _, err := out.ContentBytes(); err == nil {
			t.Fatal("invalid binary download accepted")
		}
	}
	plain := Export{Format: "json", Content: `{"safe":true}`}
	if b, err := plain.ContentBytes(); err != nil || string(b) != plain.Content {
		t.Fatal("text export contract changed")
	}
}

// Optional artifacts are written only for explicit local parser/visual acceptance.
func TestCampaignPDFVisualFixtures(t *testing.T) {
	dir := os.Getenv("FFUUZZ_PDF_TEST_OUTPUT_DIR")
	if dir == "" {
		t.Skip("PDF visual acceptance output not requested")
	}
	if !filepath.IsAbs(dir) {
		t.Fatal("absolute PDF acceptance directory required")
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	s := reportSnapshot(137)
	s.Campaign.Name = "Проверка API - Кириллица и безопасность"
	s.Campaign.TestsDone = 2400
	s.Campaign.CreatedAt = s.AsOf.Add(-time.Hour)
	s.Campaign.UpdatedAt = s.AsOf
	for i := range s.Findings {
		s.Findings[i].CreatedAt = s.AsOf.Add(-time.Duration(i) * time.Second)
	}
	s.Findings[0].Endpoint = "/api/" + strings.Repeat("long-path-segment-", 80) + "/last-marker"
	s.Findings[1].Endpoint = "/<script>untrusted</script>/) Tj /OpenAction /JavaScript"
	s.Findings[2].Endpoint = "/unicode/漢字/😀/\u202e/end-marker"
	fixtures := []struct {
		name    string
		options CampaignOptions
	}{
		{"full", CampaignOptions{Format: "pdf"}},
		{"executive", CampaignOptions{Format: "pdf", Preset: "executive"}},
		{"selected", CampaignOptions{Format: "pdf", Sections: []string{"evidence", "findings"}}},
	}
	for _, fixture := range fixtures {
		out, err := RenderCampaign(context.Background(), s, fixture.options)
		if err != nil {
			t.Fatal(err)
		}
		data, err := out.ContentBytes()
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, fixture.name+".pdf"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	// Expected IDs and endpoints let an independent PDF parser check every record.
	manifest, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "snapshot.json"), manifest, 0600); err != nil {
		t.Fatal(err)
	}
}
