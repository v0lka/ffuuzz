// Package findingreport renders evidence about findings. It does not replace
// the existing traffic-summary utility or claim that anomalies prove exploitability.
package findingreport

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"html/template"
	"strings"
	"time"

	"ffuuzz/internal/model"
)

type Entry struct {
	Finding       model.Finding          `json:"finding"`
	EvidenceState string                 `json:"evidence_state"`
	Artifact      *model.ArtifactPayload `json:"artifact,omitempty"`
	Reproduction  []string               `json:"reproduction_steps"`
}
type Report struct {
	SchemaVersion int       `json:"schema_version"`
	GeneratedAt   time.Time `json:"generated_at"`
	CampaignID    string    `json:"campaign_id,omitempty"`
	Entries       []Entry   `json:"findings"`
	Redacted      bool      `json:"redacted"`
	NextOffset    *int      `json:"next_offset,omitempty"`
	Partial       bool      `json:"partial,omitempty"`
}
type Export struct {
	Format     string `json:"format"`
	MIMEType   string `json:"mime_type"`
	Content    string `json:"content"`
	Encoding   string `json:"encoding,omitempty"` // Binary formats use base64 in JSON transports.
	Redacted   bool   `json:"redacted"`
	NextOffset *int   `json:"next_offset,omitempty"`
	Partial    bool   `json:"partial,omitempty"`
}

// The fixed template is shared; each render owns its output buffer.
var previewHTML = template.Must(template.New("report").Funcs(template.FuncMap{"artifact": artifactText}).Parse(`<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'"><title>FFUUZZ findings</title></head><body><h1>FFUUZZ findings</h1><p>Generated: {{.GeneratedAt}}</p><p>Evidence is redacted. Anomalies require human review.</p>{{if .Partial}}<p><strong>Partial preview.</strong> Additional findings are omitted.{{if .NextOffset}} Continue with offset {{.NextOffset}}.{{else}} Narrow the filters to read the remaining findings.{{end}}</p>{{end}}{{range .Entries}}<section><h2>{{.Finding.ID}}</h2><p>{{.Finding.Type}} · {{.Finding.Status}} · {{.Finding.Severity}}</p><pre>{{.Finding.Method}} {{.Finding.Endpoint}}</pre><p>Evidence: {{.EvidenceState}}</p><p>Reproduction: {{.Finding.ReproduceStatus}} ({{.Finding.ReproduceRuns}} runs; reproducibility {{.Finding.Reproducibility}})</p><ol>{{range .Reproduction}}<li>{{.}}</li>{{end}}</ol>{{if .Artifact}}<details><summary>Artifact preview (redacted)</summary><pre>{{artifact .Artifact}}</pre></details>{{end}}</section>{{end}}</body></html>`))

func Render(r Report, format string) (Export, error) {
	// A continuation always means the bounded preview omitted remaining findings.
	r.Partial = r.Partial || r.NextOffset != nil
	var b bytes.Buffer
	out := Export{Format: format, Redacted: true, NextOffset: r.NextOffset, Partial: r.Partial}
	switch format {
	case "json":
		data, err := json.MarshalIndent(r, "", "  ")
		if err != nil {
			return out, err
		}
		b.Write(data)
		out.MIMEType = "application/json"
	case "csv":
		w := csv.NewWriter(&b)
		header := []string{"id", "campaign_id", "type", "status", "severity", "method", "endpoint", "reproduce_status", "reproduce_runs", "reproducibility", "evidence", "artifact_preview", "reproduction_steps"}
		if r.Partial {
			header = append(header, "preview_partial", "next_offset")
		}
		if err := w.Write(header); err != nil {
			return out, err
		}
		for _, e := range r.Entries {
			f := e.Finding
			artifact, err := artifactText(e.Artifact)
			if err != nil {
				return out, err
			}
			next := ""
			if r.NextOffset != nil {
				next = fmt.Sprint(*r.NextOffset)
			}
			row := []string{f.ID, f.CampaignID, string(f.Type), string(f.Status), string(f.Severity), f.Method, f.Endpoint, f.ReproduceStatus, fmt.Sprint(f.ReproduceRuns), fmt.Sprint(f.Reproducibility), e.EvidenceState, artifact, strings.Join(e.Reproduction, "\n")}
			if r.Partial {
				row = append(row, "true", next)
			}
			for i := range row {
				row[i] = csvSafe(row[i])
			}
			if err := w.Write(row); err != nil {
				return out, err
			}
		}
		w.Flush()
		if err := w.Error(); err != nil {
			return out, err
		}
		out.MIMEType = "text/csv"
	case "markdown":
		fmt.Fprintf(&b, "# FFUUZZ findings\n\nGenerated: %s\n\nEvidence is redacted. Anomalies require human review.\n", r.GeneratedAt.Format(time.RFC3339))
		if r.Partial {
			b.WriteString("\nPartial preview. Additional findings are omitted. ")
			if r.NextOffset != nil {
				fmt.Fprintf(&b, "Continue with offset %d.\n", *r.NextOffset)
			} else {
				b.WriteString("Narrow the filters to read the remaining findings.\n")
			}
		}
		for _, e := range r.Entries {
			f := e.Finding
			fmt.Fprintf(&b, "\n## %s\n\n- Type: %s\n- Status: %s\n- Severity: %s\n- Endpoint: %s %s\n- Reproduction: %s (%d runs)\n- Evidence: %s\n", md(f.ID), md(string(f.Type)), md(string(f.Status)), md(string(f.Severity)), md(f.Method), md(f.Endpoint), md(f.ReproduceStatus), f.ReproduceRuns, md(e.EvidenceState))
			for _, step := range e.Reproduction {
				fmt.Fprintf(&b, "- %s\n", md(step))
			}
			artifact, err := artifactText(e.Artifact)
			if err != nil {
				return out, err
			}
			if artifact != "" {
				fmt.Fprintf(&b, "\nArtifact preview (redacted):\n\n    %s\n", strings.ReplaceAll(artifact, "\n", "\n    "))
			}
		}
		out.MIMEType = "text/markdown"
	case "html":
		if err := previewHTML.Execute(&b, r); err != nil {
			return out, err
		}
		out.MIMEType = "text/html"
	default:
		return out, fmt.Errorf("unsupported report format")
	}
	out.Content = b.String()
	return out, nil
}
func artifactText(p *model.ArtifactPayload) (string, error) {
	if p == nil {
		return "", nil
	}
	b, err := json.MarshalIndent(p, "", "  ")
	return string(b), err
}
func csvSafe(s string) string {
	trim := strings.TrimLeft(s, " \t\r\n")
	if len(trim) > 0 && strings.ContainsRune("=+-@", rune(trim[0])) {
		return "'" + s
	}
	return s
}

// Reuse the immutable escaping rules across report fields and concurrent renders.
var markdownReplacer = strings.NewReplacer("\\", "\\\\", "&", "&amp;", "<", "&lt;", ">", "&gt;", "[", "\\[", "]", "\\]", "`", "\\`", "\n", " ", "\r", " ")

func md(s string) string {
	return markdownReplacer.Replace(s)
}
