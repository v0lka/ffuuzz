package operations

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"

	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

// Rendering uses native RPC semantics without inventing HTTP severity or receipts.
func (s *ReportService) grpcCampaignReport(ctx context.Context, id string, options findingreport.CampaignOptions) (*findingreport.Export, error) {
	snapshot, err := s.cfg.GRPCReports.GRPCCampaignReportSnapshot(ctx, id)
	if err != nil {
		return nil, reportError(err)
	}
	if snapshot == nil {
		return nil, Fail("NOT_FOUND", "gRPC campaign not found", KindNotFound)
	}
	safe, err := safeGRPCReportSnapshot(ctx, *snapshot, id)
	if err != nil {
		return nil, reportError(err)
	}
	out, err := findingreport.RenderGRPCCampaign(ctx, safe, options)
	return out, reportError(err)
}

var grpcReportMethod = regexp.MustCompile(`^/[A-Za-z_][A-Za-z0-9_.]*/[A-Za-z_][A-Za-z0-9_]*$`)
var grpcReportField = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Defense in depth also covers alternate report stores supplied by integrations.
func safeGRPCReportSnapshot(ctx context.Context, source model.GRPCCampaignReportSnapshot, id string) (model.GRPCCampaignReportSnapshot, error) {
	out := source
	if source.AsOf.IsZero() || source.Campaign.ID != id || ValidateID(source.Campaign.SchemaID) != nil {
		return out, errors.New("invalid native report snapshot")
	}
	if len(source.Findings) > model.MaxReportFindings {
		return out, model.ErrReportLimit
	}
	c := source.Campaign
	c.ErrorCode = ""
	// Retained inputs have their own allowlist, including alternate history stores.
	if !c.CompletionReason.Valid() {
		c.CompletionReason = ""
	}
	manifest, err := safeGRPCRunManifest(c.Run, id)
	if err != nil {
		return out, err
	}
	c.Run = manifest
	c.Status = reportEnum(c.Status, "RUNNING", "FINISHED", "STOPPED", "FAILED", "INTERRUPTED")
	c.Method = safeGRPCReportMethod(c.Method)
	if c.Tests < 0 || c.CallsIssued < 0 || c.MaxRPCs < 0 || c.Findings < 0 || !validGRPCReportStats(c.Stats) {
		return out, errors.New("invalid native report counters")
	}
	out.Campaign = c
	out.Findings = make([]model.GRPCReportFinding, 0, len(source.Findings))
	seen := make(map[string]bool, len(source.Findings))
	data, err := json.Marshal(c)
	if err != nil {
		return out, err
	}
	bytesRead := len(data)
	for _, f := range source.Findings {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		fid, err := uuid.Parse(f.ID)
		if err != nil || seen[fid.String()] || f.CampaignID != id || f.SchemaID != c.SchemaID {
			return out, errors.New("invalid native finding identity")
		}
		f.ID = fid.String()
		seen[f.ID] = true
		if f.Runs < 0 || f.Matched < 0 || f.Matched > f.Runs || f.ReproductionCalls < 0 || !validGRPCReportStats(f.ReproductionStats) {
			return out, errors.New("invalid native finding counters")
		}
		// Enums carry labels only; custom metadata keys and value digests are excluded.
		f.Criterion.Kind = reportEnum(f.Criterion.Kind, "GRPC_STATUS_CHANGE", "GRPC_STREAM_INTERRUPTION", "GRPC_MALFORMED_RESPONSE", "GRPC_METADATA_DISCLOSURE")
		if f.Criterion.StatusCode < 0 || f.Criterion.StatusCode > 16 {
			return out, errors.New("invalid native finding status code")
		}
		f.Operator = reportEnum(f.Operator, "field_removal", "numeric_boundary", "oversized_string", "type_substitution", "unknown_field", "invalid_wire_type")
		method := safeGRPCReportMethod(f.Method)
		f.MetadataTruncated = f.MetadataTruncated || method != f.Method
		f.Method = method
		if len(f.Field) > 256 || (f.Field != "" && !grpcReportField.MatchString(f.Field)) {
			f.Field, f.MetadataTruncated = "[redacted field]", true
		}
		if f.Reproduced != nil {
			value := *f.Reproduced
			f.Reproduced = &value
		}
		data, err := json.Marshal(f)
		if err != nil {
			return out, err
		}
		bytesRead += len(data)
		if bytesRead > model.MaxReportSnapshotBytes {
			return out, model.ErrReportLimit
		}
		out.Findings = append(out.Findings, f)
	}
	return out, nil
}

var grpcSchemaDigest = regexp.MustCompile(`^[a-f0-9]{64}$`)

// Missing legacy manifests remain unknown; valid manifests carry no replay secrets.
func safeGRPCRunManifest(source *model.GRPCRunManifest, id string) (*model.GRPCRunManifest, error) {
	if source == nil {
		return nil, nil
	}
	m := *source
	m.Build = model.CopyBuildInfo(source.Build)
	knownAlgorithm := m.AlgorithmVersion == "grpc-mutations/1" || m.AlgorithmVersion == "grpc-mutations/2"
	if m.ID != id || m.ConfigVersion != model.GRPCRunConfigVersion || !knownAlgorithm ||
		!grpcSchemaDigest.MatchString(m.SchemaDigest) || m.RecordingID != "" && ValidateID(m.RecordingID) != nil ||
		m.MaxTests < 1 || m.MaxTests > 1000 || m.MaxRPCs < 3 || m.MaxRPCs > 10000 ||
		m.DurationSec < 1 || m.DurationSec > 600 || m.RPS < 1 || m.RPS > 1000 || m.ConfirmRuns < 3 || m.ConfirmRuns > 10 ||
		m.RequestMessages < 1 || m.RequestMessages > 32 || m.RequestBytes < 0 || m.RequestBytes > 4<<20 ||
		len(m.Operators) < 1 || len(m.Operators) > 6 {
		return nil, errors.New("invalid native run manifest")
	}
	seen := map[string]bool{}
	m.Operators = append([]string(nil), source.Operators...)
	for _, operator := range m.Operators {
		if seen[operator] || reportEnum(operator, "field_removal", "numeric_boundary", "oversized_string", "type_substitution", "unknown_field", "invalid_wire_type") != operator {
			return nil, errors.New("invalid native run operators")
		}
		seen[operator] = true
	}
	return &m, nil
}

// Invalid method text cannot become an endpoint, URL or embedded credential.
func safeGRPCReportMethod(method string) string {
	if len(method) > 512 || !grpcReportMethod.MatchString(method) {
		return "[redacted method]"
	}
	return method
}

func validGRPCReportStats(s model.GRPCReplayStats) bool {
	return s.Attempts >= 0 && s.HeadersSent >= 0 && s.MessagesSent >= 0 && s.HeadersReceived >= 0 && s.MessagesReceived >= 0 && s.RetriesRejected >= 0
}
