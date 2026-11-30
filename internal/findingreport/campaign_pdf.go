package findingreport

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"
	"unicode"

	"ffuuzz/internal/model"
	"github.com/signintech/gopdf"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
)

// A page budget also bounds the PDF library's in-memory display list.
const MaxCampaignPDFPages = 500

const pdfMargin = 48.0
const pdfBodyBottom = 785.0
const pdfWidth = 595.28 - 2*pdfMargin

type pdfTextStyle struct {
	family string
	size   float64
	color  [3]uint8
}

var pdfBody = pdfTextStyle{"regular", 9.5, [3]uint8{35, 43, 53}}
var pdfSmall = pdfTextStyle{"regular", 8, [3]uint8{80, 90, 102}}
var pdfHeading = pdfTextStyle{"bold", 14, [3]uint8{23, 63, 91}}
var pdfItemHeading = pdfTextStyle{"bold", 10, [3]uint8{23, 63, 91}}

// Each report owns its document and font state; concurrent exports share no buffers.
type campaignPDF struct {
	ctx context.Context
	doc gopdf.GoPdf
	y   float64
}

// Only embedded fonts and text are used: no HTML, remote assets, PDF imports or links.
func renderCampaignPDF(ctx context.Context, dest io.Writer, d CampaignDocument) error {
	p, err := newCampaignPDF(ctx, d.GeneratedAt)
	if err != nil {
		return err
	}
	if err := p.cover(d); err != nil {
		return err
	}
	for _, section := range d.Sections {
		if err := p.section(section, d); err != nil {
			return err
		}
	}
	return p.writeTo(dest)
}

// Both protocol reports own independent fonts and bounded page state.
func newCampaignPDF(ctx context.Context, generated time.Time) (*campaignPDF, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p := &campaignPDF{ctx: ctx}
	p.doc.Start(gopdf.Config{PageSize: *gopdf.PageSizeA4})
	if err := p.doc.AddTTFFontData("regular", goregular.TTF); err != nil {
		return nil, err
	}
	if err := p.doc.AddTTFFontData("bold", gobold.TTF); err != nil {
		return nil, err
	}
	// Metadata is fixed so user strings cannot introduce PDF dictionary entries.
	p.doc.SetInfo(gopdf.PdfInfo{Title: "FFUUZZ campaign report", Creator: "FFUUZZ", CreationDate: generated})
	if err := p.newPage(); err != nil {
		return nil, err
	}
	return p, nil
}

// Latch every serialization failure before returning an apparently complete file.
func (p *campaignPDF) writeTo(dest io.Writer) error {
	if err := p.footers(); err != nil {
		return err
	}
	// Upstream WriteTo does not propagate every nested writer error. Latch the
	// first failure ourselves so a canceled or oversized file is never successful.
	w := &pdfOutputWriter{ctx: p.ctx, dest: dest}
	_, err := p.doc.WriteTo(w)
	if w.err != nil {
		return w.err
	}
	if err != nil {
		return err
	}
	return p.ctx.Err()
}

// newPage reserves separate header, body and footer regions on every A4 page.
func (p *campaignPDF) newPage() error {
	if err := p.ctx.Err(); err != nil {
		return err
	}
	if p.doc.GetNumberOfPages() >= MaxCampaignPDFPages {
		return model.ErrReportLimit
	}
	p.doc.AddPage()
	if err := p.setStyle(pdfSmall); err != nil {
		return err
	}
	p.doc.SetXY(pdfMargin, 32)
	if err := p.doc.Text("FFUUZZ / CAMPAIGN REPORT"); err != nil {
		return err
	}
	p.doc.SetStrokeColor(210, 218, 225)
	p.doc.Line(pdfMargin, 42, pdfMargin+pdfWidth, 42)
	p.y = 66
	return nil
}

func (p *campaignPDF) setStyle(style pdfTextStyle) error {
	if err := p.doc.SetFont(style.family, "", style.size); err != nil {
		return err
	}
	p.doc.SetTextColor(style.color[0], style.color[1], style.color[2])
	return nil
}

// Missing glyphs and directional controls stay visible as explicit Unicode codes.
func (p *campaignPDF) displayText(value string) (string, error) {
	var b strings.Builder
	for _, r := range value {
		if err := p.ctx.Err(); err != nil {
			return "", err
		}
		present, err := p.doc.IsCurrFontContainGlyph(r)
		if err != nil {
			return "", err
		}
		if !present || unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			fmt.Fprintf(&b, "[U+%04X]", r)
		} else {
			b.WriteRune(r)
		}
	}
	return b.String(), nil
}

// paragraph wraps even unbroken URLs and restores its font after a page break.
func (p *campaignPDF) paragraph(value string, style pdfTextStyle, after float64) error {
	if err := p.setStyle(style); err != nil {
		return err
	}
	text, err := p.displayText(value)
	if err != nil {
		return err
	}
	if text == "" {
		p.y += after
		return nil
	}
	lines, err := p.doc.SplitTextWithWordWrap(text, pdfWidth)
	if err != nil {
		return err
	}
	for _, line := range lines {
		if err := p.ctx.Err(); err != nil {
			return err
		}
		if p.y > pdfBodyBottom {
			if err := p.newPage(); err != nil {
				return err
			}
			if err := p.setStyle(style); err != nil {
				return err
			}
		}
		p.doc.SetXY(pdfMargin, p.y)
		if err := p.doc.Text(line); err != nil {
			return err
		}
		p.y += style.size * 1.5
	}
	p.y += after
	return nil
}

// Keep headings with following content rather than stranding them at page bottoms.
func (p *campaignPDF) heading(title string, style pdfTextStyle, room float64) error {
	if p.y+room > pdfBodyBottom {
		if err := p.newPage(); err != nil {
			return err
		}
	}
	p.y += 8
	return p.paragraph(title, style, 6)
}

func (p *campaignPDF) cover(d CampaignDocument) error {
	if err := p.paragraph(d.Title, pdfTextStyle{"bold", 24, pdfHeading.color}, 7); err != nil {
		return err
	}
	if d.Author != "" {
		if err := p.paragraph(d.Author, pdfBody, 5); err != nil {
			return err
		}
	}
	if err := p.paragraph(d.Campaign.Name, pdfHeading, 10); err != nil {
		return err
	}
	if d.ActiveRunBuild != nil {
		data, _ := json.Marshal(d.ActiveRunBuild)
		if err := p.paragraph("Active run build: "+string(data), pdfSmall, 4); err != nil {
			return err
		}
	}
	// Snapshot provenance and recorded counters are distinct from derived totals.
	for _, line := range []string{
		"Campaign: " + d.Campaign.ID,
		fmt.Sprintf("Status: %s | Interim: %t", d.Campaign.Status, d.Interim),
		"Snapshot: " + d.AsOf.Format(time.RFC3339Nano),
		"Generated: " + d.GeneratedAt.Format(time.RFC3339Nano),
		fmt.Sprintf("Scope: %s | Redacted: %t", d.Scope, d.Redacted),
		fmt.Sprintf("Tests: %d | Recorded finding counter: %d", d.Campaign.TestsDone, d.Campaign.FindingsTotal),
	} {
		if err := p.paragraph(line, pdfBody, 2); err != nil {
			return err
		}
	}
	p.y += 8
	if err := p.paragraph(d.Notice, pdfSmall, 5); err != nil {
		return err
	}
	return p.paragraph("Unsupported font glyphs and control characters appear as [U+XXXX]. Endpoint text is displayed without active links.", pdfSmall, 8)
}

// Section order is the validated user selection; absent sections are never rendered.
func (p *campaignPDF) section(name string, d CampaignDocument) error {
	titles := map[string]string{"summary": "Summary", "findings": "Findings", "reproduction": "Reproduction", "evidence": "Evidence receipts"}
	if d.SectionTitles[name] != "" {
		titles[name] = d.SectionTitles[name]
	}
	if err := p.heading(titles[name], pdfHeading, 90); err != nil {
		return err
	}
	switch name {
	case "summary":
		return p.summary(*d.Summary)
	case "findings":
		if len(*d.Findings) == 0 {
			return p.paragraph("No findings in this snapshot.", pdfBody, 10)
		}
		for i, f := range *d.Findings {
			if err := p.finding(i+1, f); err != nil {
				return err
			}
		}
	case "reproduction":
		return p.reproduction(*d.Reproduction)
	case "evidence":
		if err := p.paragraph("Consult each file verification flag and artifact state. Missing or changed evidence is never silently substituted.", pdfSmall, 10); err != nil {
			return err
		}
		if len(*d.Evidence) == 0 {
			return p.paragraph("No evidence receipts in this snapshot.", pdfBody, 10)
		}
		for _, e := range *d.Evidence {
			if err := p.heading(e.FindingID, pdfItemHeading, 56); err != nil {
				return err
			}
			artifact := e.ArtifactID
			if artifact == "" {
				artifact = "not recorded"
			}
			if err := p.paragraph(fmt.Sprintf("Receipt: %s | Artifact: %s | File verified: %t", e.ReceiptState, artifact, e.FileVerified), pdfBody, 7); err != nil {
				return err
			}
			if e.Artifact != nil {
				if err := p.jsonParagraphs(e.Artifact); err != nil {
					return err
				}
			}
			if e.MLScore != nil {
				if err := p.jsonParagraphs(map[string]any{"ml_score": e.MLScore}); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (p *campaignPDF) summary(s CampaignSummary) error {
	if err := p.paragraph(fmt.Sprintf("Total findings: %d", s.Total), pdfItemHeading, 8); err != nil {
		return err
	}
	groups := []struct {
		label  string
		counts map[string]int
	}{
		{"Finding type", s.ByType}, {"Triage status", s.ByStatus}, {"Severity", s.BySeverity},
		{"Reproduction status", s.ByReproduction}, {"Evidence receipt", s.ByEvidence},
	}
	for _, group := range groups {
		if err := p.heading(group.label, pdfItemHeading, 46); err != nil {
			return err
		}
		keys := make([]string, 0, len(group.counts))
		for key := range group.counts {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		if len(keys) == 0 {
			if err := p.paragraph("No records.", pdfBody, 2); err != nil {
				return err
			}
		}
		for _, key := range keys {
			if err := p.paragraph(fmt.Sprintf("%s: %d", key, group.counts[key]), pdfBody, 2); err != nil {
				return err
			}
		}
	}
	return nil
}

func (p *campaignPDF) finding(index int, f CampaignFinding) error {
	if err := p.heading(fmt.Sprintf("Finding %d | %s", index, f.Type), pdfItemHeading, 92); err != nil {
		return err
	}
	for _, line := range []string{
		"ID: " + f.ID,
		fmt.Sprintf("Severity: %s | Triage status: %s", f.Severity, f.Status),
		f.Method + " " + f.Endpoint,
		fmt.Sprintf("Created: %s | Minimized: %t | Metadata truncated: %t", f.CreatedAt.Format(time.RFC3339Nano), f.Minimized, f.MetadataTruncated),
	} {
		if err := p.paragraph(line, pdfBody, 3); err != nil {
			return err
		}
	}
	// A deduplicated finding keeps its initial run; legacy findings may lack one.
	if f.RunID != "" {
		if err := p.paragraph("Initial run: "+f.RunID, pdfBody, 3); err != nil {
			return err
		}
	}
	p.y += 6
	return nil
}

// Instructions describe explicit user actions; producing a report starts no traffic.
func (p *campaignPDF) reproduction(rows []CampaignReproduction) error {
	for _, step := range []string{
		"1. Inspect the finding and its original artifact locally. Redacted exports are not exact replay payloads.",
		"2. When authorized, call reproduce_finding with finding_id, runs 1-20 and a new request_key.",
		"3. Poll get_finding_detail until reproduction is terminal; review controls and evidence separately from exploitability.",
	} {
		if err := p.paragraph(step, pdfSmall, 4); err != nil {
			return err
		}
	}
	if len(rows) == 0 {
		return p.paragraph("No reproduction records in this snapshot.", pdfBody, 10)
	}
	for _, r := range rows {
		if err := p.heading(r.FindingID, pdfItemHeading, 56); err != nil {
			return err
		}
		if err := p.paragraph(fmt.Sprintf("Status: %s | Requested runs: %d | Recorded reproducibility: %.3g", r.Status, r.Runs, r.Reproducibility), pdfBody, 7); err != nil {
			return err
		}
		if len(r.Steps) > 0 {
			if err := p.jsonParagraphs(r); err != nil {
				return err
			}
		}
	}
	return nil
}

// Total page count is known only after all selected sections have been laid out.
func (p *campaignPDF) footers() error {
	pages := p.doc.GetNumberOfPages()
	for page := 1; page <= pages; page++ {
		if err := p.ctx.Err(); err != nil {
			return err
		}
		if err := p.doc.SetPage(page); err != nil {
			return err
		}
		if err := p.setStyle(pdfSmall); err != nil {
			return err
		}
		p.doc.SetXY(pdfMargin, 818)
		if err := p.doc.Text(fmt.Sprintf("Campaign snapshot | Page %d of %d", page, pages)); err != nil {
			return err
		}
	}
	return nil
}

// Line-wise layout preserves evidence text while enforcing the shared page budget.
func (p *campaignPDF) jsonParagraphs(value any) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	for _, line := range strings.Split(string(data), "\n") {
		if err := p.paragraph(line, pdfSmall, 0); err != nil {
			return err
		}
	}
	return nil
}

// A sticky error protects against upstream serializers that ignore Write errors.
type pdfOutputWriter struct {
	ctx  context.Context
	dest io.Writer
	err  error
}

func (w *pdfOutputWriter) Write(b []byte) (int, error) {
	if w.err == nil {
		w.err = w.ctx.Err()
	}
	if w.err != nil {
		return 0, w.err
	}
	n, err := w.dest.Write(b)
	if err == nil && n != len(b) {
		err = io.ErrShortWrite
	}
	w.err = err
	return n, err
}
