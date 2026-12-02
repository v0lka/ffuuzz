package findingreport

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"ffuuzz/internal/model"
)

// Campaign reports contain every finding in the snapshot or fail as a whole.
const MaxCampaignReportBytes = 8 << 20
const ReportNotice = "Anomalies require human review. Configuration, request/response bodies, query values, URL credentials and local artifact paths are excluded. Names and endpoint paths may still contain sensitive data; review before sharing. Evidence states describe database receipts; files are not verified by this report. Requested reproduction runs are a stored budget, not a completed replay count. Reproducibility requires a recorded terminal result. A snapshot does not prove test coverage or exploitability."

// Options only selects built-in sections; it never executes a supplied template.
type CampaignOptions struct {
	Format        string            `json:"format,omitempty"`
	Preset        string            `json:"preset,omitempty"`
	Sections      []string          `json:"sections,omitempty"`
	ArtifactMode  string            `json:"artifact_mode,omitempty"`
	Title         string            `json:"title,omitempty"`
	Author        string            `json:"author,omitempty"`
	SectionTitles map[string]string `json:"section_titles,omitempty"`
}

// NormalizeCampaignOptions fixes defaults before any database work starts.
func NormalizeCampaignOptions(in CampaignOptions) (CampaignOptions, error) {
	// Titles are inert text, not HTML or executable template source.
	validText := func(s string, max int) bool {
		return len(s) <= max && utf8.ValidString(s) && strings.IndexFunc(s, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) < 0
	}
	if !validText(in.Title, 200) || !validText(in.Author, 200) {
		return in, fmt.Errorf("title and author must be plain text of at most 200 bytes")
	}
	if in.ArtifactMode == "" {
		in.ArtifactMode = "none"
	}
	if in.ArtifactMode != "none" && in.ArtifactMode != "redacted" && in.ArtifactMode != "raw" {
		return in, fmt.Errorf("artifact_mode must be none, redacted or raw")
	}
	if len(in.SectionTitles) > 4 {
		return in, fmt.Errorf("too many section titles")
	}
	titles := map[string]string{}
	for key, value := range in.SectionTitles {
		if (key != "summary" && key != "findings" && key != "reproduction" && key != "evidence") || !validText(value, 120) || strings.TrimSpace(value) == "" {
			return in, fmt.Errorf("section_titles must map built-in section names to plain text of at most 120 bytes")
		}
		titles[key] = value
	}
	in.SectionTitles = titles
	if in.Format == "" {
		in.Format = "html"
	}
	switch in.Format {
	case "json", "html", "markdown", "csv", "pdf":
	default:
		return in, fmt.Errorf("format must be json, html, markdown, csv or pdf")
	}
	if in.Preset == "" {
		in.Preset = "full"
	}
	var defaults []string
	switch in.Preset {
	case "full":
		defaults = []string{"summary", "findings", "reproduction", "evidence"}
	case "executive":
		defaults = []string{"summary"}
	case "technical":
		defaults = []string{"findings", "reproduction", "evidence"}
	default:
		return in, fmt.Errorf("preset must be full, executive or technical")
	}
	if in.Sections == nil {
		in.Sections = defaults
	}
	if len(in.Sections) == 0 || len(in.Sections) > 4 {
		return in, fmt.Errorf("sections must contain 1–4 distinct built-in sections")
	}
	seen := map[string]bool{}
	for _, section := range in.Sections {
		switch section {
		case "summary", "findings", "reproduction", "evidence":
		default:
			return in, fmt.Errorf("unknown report section")
		}
		if seen[section] {
			return in, fmt.Errorf("duplicate report section")
		}
		seen[section] = true
	}
	// Own the selection so the caller cannot change a report while it renders.
	in.Sections = append([]string(nil), in.Sections...)
	return in, nil
}

// Summary counts finding records, not distinct vulnerabilities or successful attacks.
type CampaignSummary struct {
	Total          int            `json:"total_findings"`
	ByType         map[string]int `json:"by_type"`
	ByStatus       map[string]int `json:"by_status"`
	BySeverity     map[string]int `json:"by_severity"`
	ByReproduction map[string]int `json:"by_reproduction"`
	ByEvidence     map[string]int `json:"by_evidence_receipt"`
}

// Each section uses an allowlist, so disabling evidence also removes its fields.
type CampaignFinding struct {
	ID                string    `json:"id"`
	RunID             string    `json:"run_id,omitempty"`
	Type              string    `json:"type"`
	Status            string    `json:"status"`
	Severity          string    `json:"severity"`
	CreatedAt         time.Time `json:"created_at"`
	Method            string    `json:"method"`
	Endpoint          string    `json:"endpoint"`
	Minimized         bool      `json:"minimized"`
	MetadataTruncated bool      `json:"metadata_truncated"`
}
type CampaignReproduction struct {
	FindingID       string                   `json:"finding_id"`
	Status          string                   `json:"status"`
	Runs            int                      `json:"requested_runs"`
	Reproducibility float64                  `json:"reproducibility"`
	Steps           []model.ReportReplayStep `json:"steps,omitempty"`
	ArtifactState   string                   `json:"artifact_state,omitempty"`
	Instructions    []string                 `json:"instructions,omitempty"`
}
type CampaignEvidence struct {
	FindingID    string                `json:"finding_id"`
	ArtifactID   string                `json:"artifact_id,omitempty"`
	ReceiptState string                `json:"receipt_state"`
	FileVerified bool                  `json:"file_verified"`
	Artifact     *model.ReportArtifact `json:"artifact,omitempty"`
	MLScore      *model.MLScore        `json:"ml_score,omitempty"`
}
type CampaignDocument struct {
	ActiveRunBuild *model.BuildInfo         `json:"active_run_build,omitempty"`
	SchemaVersion  int                      `json:"schema_version"`
	GeneratedAt    time.Time                `json:"generated_at"`
	AsOf           time.Time                `json:"as_of"`
	Scope          string                   `json:"scope"`
	Interim        bool                     `json:"interim"`
	Redacted       bool                     `json:"redacted"`
	Notice         string                   `json:"notice"`
	Campaign       model.CampaignReportInfo `json:"campaign"`
	Sections       []string                 `json:"sections"`
	Summary        *CampaignSummary         `json:"summary,omitempty"`
	Findings       *[]CampaignFinding       `json:"findings,omitempty"`
	Reproduction   *[]CampaignReproduction  `json:"reproduction,omitempty"`
	Evidence       *[]CampaignEvidence      `json:"evidence,omitempty"`
	Title          string                   `json:"title,omitempty"`
	Author         string                   `json:"author,omitempty"`
	SectionTitles  map[string]string        `json:"section_titles,omitempty"`
}

// campaignDocument keeps selected empty sections visible as empty arrays.
func campaignDocument(ctx context.Context, snapshot model.CampaignReportSnapshot, options CampaignOptions) (CampaignDocument, error) {
	d := CampaignDocument{SchemaVersion: 2, GeneratedAt: time.Now().UTC(), AsOf: snapshot.AsOf,
		Scope: "all_findings_at_snapshot", Interim: snapshot.Campaign.Status != model.CampaignFinished,
		Redacted: true, Notice: ReportNotice, Campaign: snapshot.Campaign, Sections: options.Sections}
	d.ActiveRunBuild = model.CopyBuildInfo(snapshot.Build)
	d.Title, d.Author, d.SectionTitles = options.Title, options.Author, options.SectionTitles
	if d.Title == "" {
		d.Title = "FFUUZZ campaign report"
	}
	if options.ArtifactMode != "none" {
		d.SchemaVersion = 3
		d.Redacted = options.ArtifactMode != "raw"
		d.Notice = "Artifact content is included only when its identity, publication receipt, size and digest checks succeed; unavailable evidence is labelled. Stored seed responses are historical observations, not fresh controls. Generating this report starts no target traffic. Redacted content omits bodies, credentials and query values and cannot provide an exact replay. Raw exports can contain credentials and private traffic; review before sharing. Paths and custom titles may contain sensitive data. Reproduction status records completed results separately from requested runs. Diagnostic groups indicate similarity, not proof of a shared vulnerability."
	}
	selected := map[string]bool{}
	for _, section := range options.Sections {
		selected[section] = true
	}
	summary := CampaignSummary{Total: len(snapshot.Findings), ByType: map[string]int{}, ByStatus: map[string]int{}, BySeverity: map[string]int{}, ByReproduction: map[string]int{}, ByEvidence: map[string]int{}}
	findings := []CampaignFinding{}
	reproduction := []CampaignReproduction{}
	evidence := []CampaignEvidence{}
	for _, f := range snapshot.Findings {
		if err := ctx.Err(); err != nil {
			return d, err
		}
		summary.ByType[f.Type]++
		summary.ByStatus[f.Status]++
		summary.BySeverity[f.Severity]++
		summary.ByReproduction[f.ReproduceStatus]++
		summary.ByEvidence[f.EvidenceState]++
		if selected["findings"] {
			findings = append(findings, CampaignFinding{ID: f.ID, RunID: f.RunID, Type: f.Type, Status: f.Status,
				Severity: f.Severity, CreatedAt: f.CreatedAt, Method: f.Method, Endpoint: f.Endpoint,
				Minimized: f.Minimized, MetadataTruncated: f.MetadataTruncated})
		}
		if selected["reproduction"] {
			r := CampaignReproduction{FindingID: f.ID, Status: f.ReproduceStatus, Runs: f.ReproduceRuns, Reproducibility: f.Reproducibility}
			if f.Artifact != nil {
				r.Steps, r.ArtifactState = f.Artifact.Steps, f.Artifact.State
				r.Instructions = []string{"Inspect the ordered mutated session, target, extraction rules and failure criterion in the evidence section or the local artifact.", "Recorded responses describe seed traffic; replay the session against an authorized target to collect new results.", "Use the finding Reproduce action or reproduce_finding, then poll until its terminal result. A requested run count does not prove completion."}
			}
			reproduction = append(reproduction, r)
		}
		if selected["evidence"] {
			e := CampaignEvidence{FindingID: f.ID, ArtifactID: f.ArtifactID, ReceiptState: f.EvidenceState, Artifact: f.Artifact, MLScore: model.SafeMLScore(f.MLScore)}
			if f.Artifact != nil {
				e.FileVerified = f.Artifact.Verified
			}
			evidence = append(evidence, e)
		}
	}
	if selected["summary"] {
		d.Summary = &summary
	}
	if selected["findings"] {
		d.Findings = &findings
	}
	if selected["reproduction"] {
		d.Reproduction = &reproduction
	}
	if selected["evidence"] {
		d.Evidence = &evidence
	}
	return d, nil
}

// reportWriter checks cancellation and size before buffering each rendered chunk.
type reportWriter struct {
	ctx    context.Context
	buffer bytes.Buffer
}

func (w *reportWriter) Write(p []byte) (int, error) {
	if err := w.ctx.Err(); err != nil {
		return 0, err
	}
	if len(p) > MaxCampaignReportBytes-w.buffer.Len() {
		return 0, model.ErrReportLimit
	}
	return w.buffer.Write(p)
}

// RenderCampaign renders trusted metadata prepared by the shared operations layer.
func RenderCampaign(ctx context.Context, snapshot model.CampaignReportSnapshot, in CampaignOptions) (*Export, error) {
	options, err := NormalizeCampaignOptions(in)
	if err != nil {
		return nil, err
	}
	d, err := campaignDocument(ctx, snapshot, options)
	if err != nil {
		return nil, err
	}
	w := &reportWriter{ctx: ctx}
	var mime string
	switch options.Format {
	case "json":
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		err, mime = enc.Encode(d), "application/json"
	case "html":
		err, mime = campaignHTML.Execute(w, d), "text/html"
	case "markdown":
		err, mime = renderCampaignMarkdown(w, d), "text/markdown"
	case "csv":
		err, mime = renderCampaignCSV(w, d), "text/csv"
	case "pdf":
		err, mime = renderCampaignPDF(ctx, w, d), "application/pdf"
	}
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := &Export{Format: options.Format, MIMEType: mime, Content: w.buffer.String(), Redacted: d.Redacted}
	// PDF bytes must remain lossless when the shared result travels through JSON.
	if options.Format == "pdf" {
		out.Content = base64.StdEncoding.EncodeToString(w.buffer.Bytes())
		out.Encoding = "base64"
	}
	return out, nil
}

// HTML uses automatic escaping and has no scripts, remote assets or supplied markup.
var campaignHTML = template.Must(template.New("campaign").Funcs(template.FuncMap{
	"json": func(v any) (string, error) { b, err := json.MarshalIndent(v, "", "  "); return string(b), err },
}).Parse(`<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'"><title>FFUUZZ campaign report</title></head><body>
<h1>{{.Title}}</h1><p>{{.Author}}</p><p>{{.Campaign.Name}}</p><p>Campaign: {{.Campaign.ID}} · {{.Campaign.Status}}</p>
{{if .ActiveRunBuild}}<p>Active run build:</p><pre>{{json .ActiveRunBuild}}</pre>{{end}}
<p>Snapshot: {{.AsOf}} · Generated: {{.GeneratedAt}} · Interim: {{.Interim}}</p><p>Scope: {{.Scope}} · Redacted: {{.Redacted}}</p><p>{{.Notice}}</p>
<p>Tests: {{.Campaign.TestsDone}} · Recorded finding counter: {{.Campaign.FindingsTotal}}</p>
{{range .Sections}}<section><h2>{{if index $.SectionTitles .}}{{index $.SectionTitles .}}{{else}}{{.}}{{end}}</h2>{{if eq . "summary"}}<pre>{{json $.Summary}}</pre>
{{else if eq . "findings"}}{{range $.Findings}}<article><h3>{{.ID}}</h3>{{if .RunID}}<p>Initial run: {{.RunID}}</p>{{end}}<p>{{.Type}} · {{.Status}} · {{.Severity}}</p><pre>{{.Method}} {{.Endpoint}}</pre><p>Created: {{.CreatedAt}} · Minimized: {{.Minimized}} · Metadata truncated: {{.MetadataTruncated}}</p></article>{{end}}
{{else if eq . "reproduction"}}<p>These are recorded results. No reproduction was started by this report.</p><pre>{{json $.Reproduction}}</pre>
{{else if eq . "evidence"}}<p>Consult each artifact state and file_verified flag before using its content.</p><pre>{{json $.Evidence}}</pre>{{end}}</section>{{end}}</body></html>`))

// Markdown stores each section as an indented JSON block, preventing embedded markup.
func renderCampaignMarkdown(w io.Writer, d CampaignDocument) error {
	if _, err := fmt.Fprintf(w, "# %s\n\nAuthor: %s\n\nCampaign: %s (%s)\n\nSnapshot: %s · Generated: %s · Status: %s · Interim: %t\n\nScope: %s · Redacted: %t\n\n%s\n\n", md(d.Title), md(d.Author), md(d.Campaign.Name), md(d.Campaign.ID), d.AsOf.Format(time.RFC3339Nano), d.GeneratedAt.Format(time.RFC3339Nano), md(string(d.Campaign.Status)), d.Interim, d.Scope, d.Redacted, d.Notice); err != nil {
		return err
	}
	if d.ActiveRunBuild != nil {
		if err := markdownJSON(w, "Active run build", d.ActiveRunBuild); err != nil {
			return err
		}
	}
	if err := markdownJSON(w, "Campaign metadata", d.Campaign); err != nil {
		return err
	}
	for _, section := range d.Sections {
		title := section
		if d.SectionTitles[section] != "" {
			title = d.SectionTitles[section]
		}
		if err := markdownJSON(w, title, campaignSection(d, section)); err != nil {
			return err
		}
	}
	return nil
}
func markdownJSON(w io.Writer, title string, value any) error {
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "## %s\n\n    %s\n\n", md(title), strings.ReplaceAll(string(b), "\n", "\n    "))
	return err
}

// CSV uses section/key/value rows so summaries and metadata survive a flat export.
func renderCampaignCSV(w io.Writer, d CampaignDocument) error {
	type reportRow struct {
		key   string
		value any
	}
	c := csv.NewWriter(w)
	if err := c.Write([]string{"section", "key", "value"}); err != nil {
		return err
	}
	meta := d
	meta.Summary, meta.Findings, meta.Reproduction, meta.Evidence = nil, nil, nil, nil
	sections := append([]string{"metadata"}, d.Sections...)
	for _, section := range sections {
		// One finding per cell avoids spreadsheet cell limits on entire arrays.
		var rows []reportRow
		if section == "metadata" {
			rows = append(rows, reportRow{"snapshot", meta})
		} else {
			switch section {
			case "summary":
				rows = append(rows, reportRow{"snapshot", d.Summary})
			case "findings":
				for _, f := range *d.Findings {
					rows = append(rows, reportRow{f.ID, f})
				}
			case "reproduction":
				for _, f := range *d.Reproduction {
					rows = append(rows, reportRow{f.FindingID, f})
				}
			case "evidence":
				for _, f := range *d.Evidence {
					rows = append(rows, reportRow{f.FindingID, f})
				}
			}
		}
		for _, row := range rows {
			b, err := json.Marshal(row.value)
			if err != nil {
				return err
			}
			if err := c.Write([]string{csvSafe(section), csvSafe(row.key), csvSafe(string(b))}); err != nil {
				return err
			}
		}
	}
	c.Flush()
	return c.Error()
}

// Section dispatch is fixed; user input cannot access arbitrary struct fields.
func campaignSection(d CampaignDocument, section string) any {
	switch section {
	case "summary":
		return d.Summary
	case "findings":
		return d.Findings
	case "reproduction":
		return d.Reproduction
	case "evidence":
		return d.Evidence
	default:
		return nil
	}
}
