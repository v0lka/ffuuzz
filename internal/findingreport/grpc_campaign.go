package findingreport

import (
	"context"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"strings"
	"time"

	"ffuuzz/internal/model"
)

const GRPCReportNotice = "Protocol anomalies require human review and do not prove exploitability. RPC calls, transport attempts and messages are distinct counters. Confirmation runs are completed campaign checks; reproduction calls belong to a separate later operation. This export starts no RPCs. Replay message bytes, target addresses, credentials, metadata keys and values, status messages, message bodies and evidence digests are excluded. Method and field names may still be sensitive; review before sharing. Evidence flags describe stored database metadata; integrity is not verified."

// Each section owns its fields, including empty arrays for selected empty sections.
type GRPCReportFinding struct {
	ID                string                    `json:"id"`
	SchemaID          string                    `json:"schema_id"`
	Method            string                    `json:"method"`
	CreatedAt         time.Time                 `json:"created_at"`
	Classification    string                    `json:"classification"`
	Criterion         model.GRPCReportCriterion `json:"criterion"`
	Operator          string                    `json:"operator"`
	Field             string                    `json:"field,omitempty"`
	Confirmed         bool                      `json:"confirmed"`
	ConfirmationRuns  int                       `json:"confirmation_runs"`
	ConfirmationMatch int                       `json:"confirmation_matched"`
	MetadataTruncated bool                      `json:"metadata_truncated"`
}
type GRPCReportReproduction struct {
	FindingID string                `json:"finding_id"`
	Status    string                `json:"status"`
	Calls     int                   `json:"calls_issued"`
	Stats     model.GRPCReplayStats `json:"stats"`
}
type GRPCReportEvidence struct {
	FindingID         string `json:"finding_id"`
	Stored            bool   `json:"stored_in_private_database"`
	Truncated         bool   `json:"truncated"`
	ContentsExported  bool   `json:"contents_exported"`
	IntegrityVerified bool   `json:"integrity_verified"`
}
type GRPCReportSummary struct {
	Total          int            `json:"total_findings"`
	ByCriterion    map[string]int `json:"by_criterion"`
	ByConfirmation map[string]int `json:"by_confirmation"`
	ByReproduction map[string]int `json:"by_reproduction"`
}
type GRPCCampaignDocument struct {
	SchemaVersion int                       `json:"schema_version"`
	Protocol      string                    `json:"protocol"`
	GeneratedAt   time.Time                 `json:"generated_at"`
	AsOf          time.Time                 `json:"as_of"`
	Scope         string                    `json:"scope"`
	Interim       bool                      `json:"interim"`
	Redacted      bool                      `json:"redacted"`
	Notice        string                    `json:"notice"`
	Campaign      model.GRPCCampaign        `json:"campaign"`
	Sections      []string                  `json:"sections"`
	Summary       *GRPCReportSummary        `json:"summary,omitempty"`
	Findings      *[]GRPCReportFinding      `json:"findings,omitempty"`
	Reproduction  *[]GRPCReportReproduction `json:"reproduction,omitempty"`
	Evidence      *[]GRPCReportEvidence     `json:"evidence,omitempty"`
}

// A nil reproduction result is incomplete only when a later operation issued calls.
func grpcReproductionState(f model.GRPCReportFinding) string {
	if f.Reproduced != nil {
		if *f.Reproduced {
			return "REPRODUCED"
		}
		return "NOT_REPRODUCED"
	}
	if f.ReproductionCalls != 0 {
		return "INCOMPLETE"
	}
	return "NOT_RUN"
}

func grpcCampaignDocument(ctx context.Context, snapshot model.GRPCCampaignReportSnapshot, options CampaignOptions) (GRPCCampaignDocument, error) {
	d := GRPCCampaignDocument{SchemaVersion: 1, Protocol: "grpc", GeneratedAt: time.Now().UTC(), AsOf: snapshot.AsOf,
		Scope: "all_findings_at_snapshot", Interim: snapshot.Campaign.Status != "FINISHED", Redacted: true,
		Notice: GRPCReportNotice, Campaign: snapshot.Campaign, Sections: options.Sections}
	summary := GRPCReportSummary{Total: len(snapshot.Findings), ByCriterion: map[string]int{}, ByConfirmation: map[string]int{}, ByReproduction: map[string]int{}}
	findings, reproduction, evidence := []GRPCReportFinding{}, []GRPCReportReproduction{}, []GRPCReportEvidence{}
	selected := map[string]bool{}
	for _, section := range options.Sections {
		selected[section] = true
	}
	for _, f := range snapshot.Findings {
		if err := ctx.Err(); err != nil {
			return d, err
		}
		confirmation := "UNCONFIRMED"
		if f.Confirmed {
			confirmation = "CONFIRMED"
		}
		state := grpcReproductionState(f)
		summary.ByCriterion[f.Criterion.Kind]++
		summary.ByConfirmation[confirmation]++
		summary.ByReproduction[state]++
		if selected["findings"] {
			findings = append(findings, GRPCReportFinding{ID: f.ID, SchemaID: f.SchemaID, Method: f.Method, CreatedAt: f.CreatedAt,
				Classification: "PROTOCOL_ANOMALY", Criterion: f.Criterion, Operator: f.Operator, Field: f.Field, Confirmed: f.Confirmed,
				ConfirmationRuns: f.Runs, ConfirmationMatch: f.Matched, MetadataTruncated: f.MetadataTruncated})
		}
		if selected["reproduction"] {
			reproduction = append(reproduction, GRPCReportReproduction{f.ID, state, f.ReproductionCalls, f.ReproductionStats})
		}
		if selected["evidence"] {
			evidence = append(evidence, GRPCReportEvidence{FindingID: f.ID, Stored: f.EvidenceStored, Truncated: f.EvidenceTruncated})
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

// Native reports share formats, presets and byte budgets with HTTP reports.
func RenderGRPCCampaign(ctx context.Context, snapshot model.GRPCCampaignReportSnapshot, in CampaignOptions) (*Export, error) {
	options, err := NormalizeCampaignOptions(in)
	if err != nil {
		return nil, err
	}
	d, err := grpcCampaignDocument(ctx, snapshot, options)
	if err != nil {
		return nil, err
	}
	w := &reportWriter{ctx: ctx}
	rows := grpcReportRows(d)
	mime := ""
	switch options.Format {
	case "json":
		encoder := json.NewEncoder(w)
		encoder.SetIndent("", "  ")
		err, mime = encoder.Encode(d), "application/json"
	case "html":
		err, mime = grpcReportHTML.Execute(w, rows), "text/html"
	case "markdown":
		err, mime = renderGRPCMarkdown(w, rows), "text/markdown"
	case "csv":
		err, mime = renderGRPCCSV(w, rows), "text/csv"
	case "pdf":
		err, mime = renderGRPCPDF(ctx, w, rows, d.GeneratedAt), "application/pdf"
	}
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := &Export{Format: options.Format, MIMEType: mime, Content: w.buffer.String(), Redacted: true}
	if options.Format == "pdf" {
		out.Content, out.Encoding = base64.StdEncoding.EncodeToString(w.buffer.Bytes()), "base64"
	}
	return out, nil
}

// One row per finding keeps CSV cells and PDF paragraphs independently bounded.
type grpcReportRow struct {
	Section string
	Key     string
	Value   any
}

func grpcReportRows(d GRPCCampaignDocument) []grpcReportRow {
	meta := d
	meta.Summary, meta.Findings, meta.Reproduction, meta.Evidence = nil, nil, nil, nil
	rows := []grpcReportRow{{"metadata", "snapshot", meta}}
	for _, section := range d.Sections {
		start := len(rows)
		switch section {
		case "summary":
			rows = append(rows, grpcReportRow{section, "snapshot", d.Summary})
		case "findings":
			for _, f := range *d.Findings {
				rows = append(rows, grpcReportRow{section, f.ID, f})
			}
		case "reproduction":
			for _, f := range *d.Reproduction {
				rows = append(rows, grpcReportRow{section, f.FindingID, f})
			}
		case "evidence":
			for _, f := range *d.Evidence {
				rows = append(rows, grpcReportRow{section, f.FindingID, f})
			}
		}
		if len(rows) == start {
			rows = append(rows, grpcReportRow{section, "empty", []any{}})
		}
	}
	return rows
}

// Automatic escaping keeps remote schema names inert in downloaded HTML.
var grpcReportHTML = template.Must(template.New("grpc-report").Funcs(template.FuncMap{
	"json": func(v any) (string, error) { b, err := json.MarshalIndent(v, "", "  "); return string(b), err },
}).Parse(`<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'"><title>FFUUZZ gRPC campaign report</title></head><body><h1>FFUUZZ gRPC campaign report</h1>{{range .}}<section><h2>{{.Section}} · {{.Key}}</h2><pre>{{json .Value}}</pre></section>{{end}}</body></html>`))

func renderGRPCMarkdown(w io.Writer, rows []grpcReportRow) error {
	if _, err := fmt.Fprintln(w, "# FFUUZZ gRPC campaign report"); err != nil {
		return err
	}
	for _, row := range rows {
		if err := markdownJSON(w, row.Section+" · "+row.Key, row.Value); err != nil {
			return err
		}
	}
	return nil
}

func renderGRPCCSV(w io.Writer, rows []grpcReportRow) error {
	c := csv.NewWriter(w)
	if err := c.Write([]string{"section", "key", "value"}); err != nil {
		return err
	}
	for _, row := range rows {
		b, err := json.Marshal(row.Value)
		if err != nil {
			return err
		}
		if err := c.Write([]string{csvSafe(row.Section), csvSafe(row.Key), csvSafe(string(b))}); err != nil {
			return err
		}
	}
	c.Flush()
	return c.Error()
}

// Native PDF text uses the shared embedded fonts, page limits and cancellation.
func renderGRPCPDF(ctx context.Context, w io.Writer, rows []grpcReportRow, generated time.Time) error {
	p, err := newCampaignPDF(ctx, generated)
	if err != nil {
		return err
	}
	if err := p.paragraph("gRPC campaign report", pdfHeading, 10); err != nil {
		return err
	}
	for _, row := range rows {
		if err := p.heading(row.Section+" | "+row.Key, pdfItemHeading, 56); err != nil {
			return err
		}
		b, err := json.MarshalIndent(row.Value, "", "  ")
		if err != nil {
			return err
		}
		for _, line := range strings.Split(string(b), "\n") {
			if err := p.paragraph(line, pdfBody, 0); err != nil {
				return err
			}
		}
	}
	return p.writeTo(w)
}
