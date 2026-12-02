package operations

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/jobruntime"
)

// CampaignReportInput shares the same options for REST and MCP.
type CampaignReportInput struct {
	CampaignID        string                        `json:"campaign_id"`
	Protocol          string                        `json:"protocol,omitempty" jsonschema:"http (default) or grpc; protocols use separate campaign identities"`
	Options           findingreport.CampaignOptions `json:"options,omitempty"`
	AllowRawArtifacts bool                          `json:"-" jsonschema:"-"`
}

// CampaignReport is a read operation: it never starts tests, reproductions or LLM calls.
func (s *ReportService) CampaignReport(ctx context.Context, in CampaignReportInput) (*findingreport.Export, error) {
	return s.campaignReport(ctx, in, false)
}

// Model reports remove literal route values before rendering any file format.
func (s *ReportService) CampaignReportForModel(ctx context.Context, in CampaignReportInput) (*findingreport.Export, error) {
	in.AllowRawArtifacts = false
	return s.campaignReport(ctx, in, true)
}

func (s *ReportService) campaignReport(ctx context.Context, in CampaignReportInput, modelFacing bool) (*findingreport.Export, error) {
	// Validate identity and section selection before acquiring storage or work slots.
	if err := ValidateID(in.CampaignID); err != nil {
		return nil, err
	}
	canonicalID, _ := uuid.Parse(in.CampaignID)
	in.CampaignID = canonicalID.String()
	options, err := findingreport.NormalizeCampaignOptions(in.Options)
	if err != nil {
		return nil, Fail("INVALID_REPORT_OPTIONS", err.Error(), KindInvalid)
	}
	// Protocol selection is explicit; never guess by trying a different store.
	if in.Protocol == "" {
		in.Protocol = "http"
	}
	if in.Protocol != "http" && in.Protocol != "grpc" {
		return nil, Fail("INVALID_PROTOCOL", "protocol must be http or grpc", KindInvalid)
	}
	// Only an explicit local REST download may include private replay bytes.
	if options.ArtifactMode == "raw" && !in.AllowRawArtifacts {
		return nil, Fail("RAW_REPORT_UNAVAILABLE", "raw artifact reports are available only through an explicit REST download", KindInvalid)
	}
	if in.Protocol == "grpc" && (options.ArtifactMode != "none" || options.Title != "" || options.Author != "" || len(options.SectionTitles) > 0) {
		return nil, Fail("INVALID_REPORT_OPTIONS", "artifact and title customization currently applies to HTTP campaign reports", KindInvalid)
	}
	if (in.Protocol == "http" && s.cfg.Reports == nil) || (in.Protocol == "grpc" && s.cfg.GRPCReports == nil) {
		return nil, Fail("REPORT_UNAVAILABLE", "campaign report storage unavailable", KindUnavailable)
	}
	reportCtx, finish, err := s.beginReport(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	// Both transports share admission, cancellation, formats and export budgets.
	if in.Protocol == "grpc" {
		return s.grpcCampaignReport(reportCtx, in.CampaignID, options)
	}
	snapshot, err := s.cfg.Reports.CampaignReportSnapshot(reportCtx, in.CampaignID)
	if err != nil {
		return nil, reportError(err)
	}
	if snapshot == nil {
		return nil, Fail("NOT_FOUND", "campaign not found", KindNotFound)
	}
	// Copy and sanitize allowlisted metadata instead of exporting a raw campaign.
	safe, err := safeReportSnapshot(reportCtx, *snapshot, in.CampaignID)
	if err != nil {
		return nil, reportError(err)
	}
	if err := s.attachReportArtifacts(reportCtx, &safe, options); err != nil {
		return nil, reportError(err)
	}
	// Sanitize structured paths, never the rendered JSON or encoded PDF file.
	if modelFacing {
		for i := range safe.Findings {
			finding := &safe.Findings[i]
			finding.Endpoint = structuralPath(finding.Endpoint)
			if finding.Artifact != nil {
				for j := range finding.Artifact.Steps {
					step := &finding.Artifact.Steps[j]
					step.Endpoint = structuralPath(step.Endpoint)
				}
			}
		}
	}
	out, err := findingreport.RenderCampaign(reportCtx, safe, options)
	return out, reportError(err)
}

// Every report shares runtime admission, cancellation and the same execution budget.
func (s *ReportService) beginReport(ctx context.Context) (context.Context, func(), error) {
	ctx, finish, err := s.coordinator.Tasks.Begin(ctx, "report", 2, 20*time.Second)
	return ctx, finish, jobruntime.TaskError(err,
		Fail("SHUTTING_DOWN", "service is shutting down", KindUnavailable),
		Fail("REPORT_BUSY", "two reports are already being generated; retry later", KindBusy))
}

func reportError(err error) error {
	if errors.Is(err, model.ErrReportLimit) {
		return Fail("REPORT_TOO_LARGE", "complete report exceeds its finding, byte or PDF page budget; use paginated finding reads", KindTooLarge)
	}
	return err
}

// Bounded projections also defend alternate store implementations used by integrations.
func safeReportSnapshot(ctx context.Context, source model.CampaignReportSnapshot, campaignID string) (model.CampaignReportSnapshot, error) {
	if source.Campaign.ID != campaignID || source.AsOf.IsZero() {
		return model.CampaignReportSnapshot{}, errors.New("invalid report snapshot")
	}
	if len(source.Findings) > model.MaxReportFindings {
		return model.CampaignReportSnapshot{}, model.ErrReportLimit
	}
	out := source
	out.Campaign.Name = reportText(source.Campaign.Name, 255)
	if !out.Campaign.Status.Valid() {
		out.Campaign.Status = "UNKNOWN"
	}
	out.Findings = make([]model.CampaignReportFinding, 0, len(source.Findings))
	seen := make(map[string]bool, len(source.Findings))
	bytesRead := 0
	for _, f := range source.Findings {
		// Store projections cannot inject preloaded or unverified artifact content.
		f.Artifact = nil
		f.MLScore = model.SafeMLScore(f.MLScore)
		if err := ctx.Err(); err != nil {
			return out, err
		}
		findingID, err := uuid.Parse(f.ID)
		if err != nil || seen[findingID.String()] || (f.ArtifactID != "" && ValidateID(f.ArtifactID) != nil) {
			return out, errors.New("invalid finding metadata in report snapshot")
		}
		f.ID = findingID.String()
		// Missing legacy run identities remain absent; supplied identities are canonical.
		if f.RunID != "" {
			runID, err := NormalizeID(f.RunID)
			if err != nil {
				return out, errors.New("invalid finding run metadata in report snapshot")
			}
			f.RunID = runID
		}
		if f.ArtifactID != "" {
			artifactID, _ := uuid.Parse(f.ArtifactID)
			f.ArtifactID = artifactID.String()
		}
		seen[f.ID] = true
		f.Type = reportEnum(f.Type, "TIMEOUT", "SERVER_ERROR", "LATENCY_REGRESSION", "REGEX_MATCH", "STATUS_CODE_CHANGE", "RESPONSE_SIZE_CHANGE", "HEADER_CHANGE", "RESPONSE_DIFF", "CONNECTION_ERROR", "OPEN_REDIRECT", "REFLECTION", "ISOLATION_FOREST_ANOMALY", "EMBEDDING_ANOMALY")
		f.Status = reportEnum(f.Status, "CONFIRMED", "UNCONFIRMED")
		f.Severity = reportEnum(f.Severity, "CRITICAL", "HIGH", "MEDIUM", "LOW", "INFO")
		if f.ReproduceStatus == "" {
			f.ReproduceStatus = "PENDING"
		}
		f.ReproduceStatus = reportEnum(f.ReproduceStatus, "PENDING", "ENQUEUED", "RUNNING", "FAILED", "NOT_REPRODUCED", "CONFIRMED", "INCONCLUSIVE")
		f.EvidenceState = reportEnum(f.EvidenceState, "MISSING", "PENDING", "READY", "FAILED")
		f.MetadataTruncated = f.MetadataTruncated || len(f.Endpoint) > 2048 || len(f.Method) > 32
		f.Method = reportText(f.Method, 32)
		f.Endpoint = reportEndpoint(f.Endpoint)
		if math.IsNaN(f.Reproducibility) || math.IsInf(f.Reproducibility, 0) || f.Reproducibility < 0 || f.Reproducibility > 1 {
			f.Reproducibility, f.MetadataTruncated = 0, true
		}
		if f.ReproduceRuns < 0 {
			f.ReproduceRuns, f.MetadataTruncated = 0, true
		}
		b, err := json.Marshal(f)
		if err != nil {
			return out, err
		}
		bytesRead += len(b)
		if bytesRead > model.MaxReportSnapshotBytes {
			return out, model.ErrReportLimit
		}
		out.Findings = append(out.Findings, f)
	}
	return out, nil
}

// Unknown enum values are not treated as arbitrary labels that could carry secrets.
func reportEnum(value string, allowed ...string) string {
	for _, item := range allowed {
		if value == item {
			return value
		}
	}
	return "UNKNOWN"
}

// Clip on UTF-8 boundaries and neutralize controls in display-only metadata.
func reportText(value string, limit int) string {
	if len(value) > limit {
		value = value[:limit]
	}
	value = strings.ToValidUTF8(value, "")
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || !utf8.ValidRune(r) {
			return ' '
		}
		return r
	}, value)
}

// Parse before clipping so long credentials and queries cannot become visible fragments.
func reportEndpoint(value string) string {
	if value == "[redacted endpoint]" {
		return value
	}
	u, err := url.Parse(value)
	if err != nil || u.Opaque != "" || (u.Scheme != "" && u.Scheme != "http" && u.Scheme != "https") {
		return "[redacted endpoint]"
	}
	u.User, u.RawQuery, u.Fragment, u.RawFragment, u.ForceQuery = nil, "", "", "", false
	return reportText(u.String(), 2048)
}
