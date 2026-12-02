package operations

import (
	"context"
	"encoding/json"
	"time"

	"ffuuzz/internal/model"
)

// Native protocol services expose private evidence only to bounded projections.
type GRPCFlow interface {
	Check(context.Context, model.GRPCCampaignInput) error
	Start(context.Context, model.GRPCCampaignInput) (*model.GRPCCampaign, error)
	Stop(context.Context, string) (*model.GRPCCampaign, error)
	Campaign(context.Context, string) (*model.GRPCCampaign, error)
	Recording(context.Context, string) (*model.GRPCRecording, error)
	Finding(context.Context, string) (*model.GRPCFinding, error)
	List(context.Context, string, string, int, int) ([]model.GRPCObject, error)
	Record(context.Context, string, *model.GRPCReplayResult) (*model.GRPCRecording, error)
	Reproduce(context.Context, string, model.GRPCReplayTLS) (bool, error)
}
type GRPCExplorer interface {
	CheckDiscovery(model.GRPCReplayInput) error
	Discover(context.Context, model.GRPCReplayInput) (*model.GRPCSchema, error)
}
type GRPCDiscoveryAction struct {
	RequestKey string                `json:"request_key"`
	Request    model.GRPCReplayInput `json:"request"`
}
type GRPCCampaignAction struct {
	RequestKey string                  `json:"request_key"`
	Config     model.GRPCCampaignInput `json:"config"`
}
type GRPCIDAction struct {
	RequestKey string              `json:"request_key"`
	ID         string              `json:"id"`
	TLS        model.GRPCReplayTLS `json:"tls,omitempty"`
}
type GRPCPage struct {
	Kind       string `json:"kind"`
	CampaignID string `json:"campaign_id,omitempty"`
	Limit      int    `json:"limit,omitempty"`
	Offset     int    `json:"offset,omitempty"`
}

// Compact logical arguments share the same byte budget through REST and MCP.
func grpcInputSize(value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return Fail("INVALID_GRPC_INPUT", "invalid gRPC action", KindInvalid)
	}
	if len(data) > MaxGRPCReplayInputBytes {
		return Fail("BODY_TOO_LARGE", "gRPC action JSON exceeds 8 MiB", KindTooLarge)
	}
	return nil
}

func (s *GRPCService) DiscoverGRPC(ctx context.Context, in GRPCDiscoveryAction) (*Operation, error) {
	if err := grpcInputSize(in); err != nil {
		return nil, err
	}
	if old, err := s.coordinator.LookupRequest(ctx, in.RequestKey, "discover_grpc", in); err != nil || old != nil {
		return old, err
	}
	if s.cfg.GRPCExplorer == nil || s.cfg.GRPCSchemas == nil {
		return nil, Fail("UNAVAILABLE", "gRPC discovery is unavailable", KindUnavailable)
	}
	if err := s.cfg.GRPCExplorer.CheckDiscovery(in.Request); err != nil {
		return nil, grpcReplayError(err)
	}
	return s.coordinator.SubmitResult(ctx, in.RequestKey, "discover_grpc", in, func(job context.Context) (string, any, error) {
		schema, err := s.cfg.GRPCExplorer.Discover(job, in.Request)
		if err != nil {
			return "", nil, protoError(grpcReplayError(err))
		}
		stored, created, err := s.cfg.GRPCSchemas.Save(job, schema)
		if err != nil {
			return "", nil, err
		}
		return stored.ID, map[string]any{"schema_id": stored.ID, "method_count": len(stored.Methods), "created": created}, nil
	})
}
func (s *GRPCService) StartGRPCCampaign(ctx context.Context, in GRPCCampaignAction) (*Operation, error) {
	if err := grpcInputSize(in); err != nil {
		return nil, err
	}
	if old, err := s.coordinator.LookupRequest(ctx, in.RequestKey, "start_grpc_campaign", in); err != nil || old != nil {
		return old, err
	}
	if s.cfg.GRPCFlow == nil {
		return nil, Fail("UNAVAILABLE", "gRPC campaigns are unavailable", KindUnavailable)
	}
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.cfg.GRPCFlow.Check(check, in.Config); err != nil {
		return nil, grpcReplayError(err)
	}
	return s.coordinator.SubmitResult(ctx, in.RequestKey, "start_grpc_campaign", in, func(job context.Context) (string, any, error) {
		campaign, err := s.cfg.GRPCFlow.Start(job, in.Config)
		if err != nil {
			return "", nil, grpcReplayError(err)
		}
		return campaign.ID, campaign, nil
	})
}
func (s *GRPCService) ReproduceGRPC(ctx context.Context, in GRPCIDAction) (*Operation, error) {
	if err := grpcInputSize(in); err != nil {
		return nil, err
	}
	if old, err := s.coordinator.LookupRequest(ctx, in.RequestKey, "reproduce_grpc_finding", in); err != nil || old != nil {
		return old, err
	}
	// Preserve receipt arguments while using one canonical runtime identity.
	id, err := NormalizeID(in.ID)
	if err != nil {
		return nil, err
	}
	if s.cfg.GRPCFlow == nil {
		return nil, Fail("UNAVAILABLE", "gRPC findings are unavailable", KindUnavailable)
	}
	return s.coordinator.SubmitResult(ctx, in.RequestKey, "reproduce_grpc_finding", in, func(job context.Context) (string, any, error) {
		job, cancel := context.WithTimeout(job, 90*time.Second)
		defer cancel()
		ok, err := s.cfg.GRPCFlow.Reproduce(job, id, in.TLS)
		return id, map[string]any{"reproduced": ok}, grpcReplayError(err)
	})
}

// Message bodies and metadata values never enter automatic REST/MCP previews.
func recordingView(r *model.GRPCRecording) GRPCRecordingView {
	return GRPCRecordingView{ID: r.ID, CreatedAt: r.CreatedAt, SchemaID: r.Exchange.SchemaID, StreamingShapeKnown: r.Exchange.SchemaID != "", Method: r.Exchange.Method,
		ClientStreaming: r.Exchange.ClientStreaming, ServerStreaming: r.Exchange.ServerStreaming, RequestMessages: r.RequestCount, ResponseMessages: r.ResponseCount,
		RequestBytes: r.RequestBytes, ResponseBytes: r.ResponseBytes, StatusCode: r.Exchange.StatusCode, DurationMs: r.Exchange.DurationMs, Incomplete: r.Incomplete, Redacted: true}
}
func findingView(r *model.GRPCFinding) GRPCFindingView {
	return GRPCFindingView{ID: r.ID, CampaignID: r.CampaignID, SchemaID: r.SchemaID, Method: r.Method, CreatedAt: r.CreatedAt, Criterion: r.Criterion,
		Operator: r.Operator, Field: r.Field, Confirmed: r.Confirmed, Runs: r.Runs, Matched: r.Matched, Reproduced: r.Reproduced,
		ReproductionCalls: r.ReproductionCalls, ReproductionStats: r.ReproductionStats, EvidenceTruncated: r.EvidenceTruncated, Classification: "PROTOCOL_ANOMALY", Redacted: true}
}
func (s *GRPCService) GRPCObject(ctx context.Context, kind, id string) (any, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if s.cfg.GRPCFlow == nil {
		return nil, Fail("UNAVAILABLE", "gRPC history is unavailable", KindUnavailable)
	}
	switch kind {
	case "campaign":
		r, err := s.cfg.GRPCFlow.Campaign(ctx, id)
		if err == nil && r == nil {
			return nil, Fail("NOT_FOUND", "gRPC campaign not found", KindNotFound)
		}
		return r, grpcReplayError(err)
	case "recording":
		r, err := s.cfg.GRPCFlow.Recording(ctx, id)
		if err != nil {
			return nil, grpcReplayError(err)
		}
		if r == nil {
			return nil, Fail("NOT_FOUND", "gRPC recording not found", KindNotFound)
		}
		return recordingView(r), nil
	case "finding":
		r, err := s.cfg.GRPCFlow.Finding(ctx, id)
		if err != nil {
			return nil, grpcReplayError(err)
		}
		if r == nil {
			return nil, Fail("NOT_FOUND", "gRPC finding not found", KindNotFound)
		}
		return findingView(r), nil
	default:
		return nil, Fail("INVALID_KIND", "invalid gRPC history kind", KindInvalid)
	}
}
func (s *GRPCService) ListGRPC(ctx context.Context, in GRPCPage) (any, error) {
	if s.cfg.GRPCFlow == nil {
		return nil, Fail("UNAVAILABLE", "gRPC history is unavailable", KindUnavailable)
	}
	if in.Limit == 0 {
		in.Limit = 20
	}
	rows, err := s.cfg.GRPCFlow.List(ctx, in.Kind, in.CampaignID, in.Limit, in.Offset)
	if err != nil {
		return nil, grpcReplayError(err)
	}
	items := []any{}
	for _, row := range rows {
		switch row.Kind {
		case "recording":
			var r model.GRPCRecording
			if err := json.Unmarshal(row.Data, &r); err != nil {
				return nil, err
			}
			items = append(items, recordingView(&r))
		case "finding":
			var r model.GRPCFinding
			if err := json.Unmarshal(row.Data, &r); err != nil {
				return nil, err
			}
			items = append(items, findingView(&r))
		case "campaign":
			var r model.GRPCCampaign
			if err := json.Unmarshal(row.Data, &r); err != nil {
				return nil, err
			}
			items = append(items, r)
		}
	}
	return GRPCListView[any]{Items: items, Limit: in.Limit, Offset: in.Offset, Redacted: true}, nil
}
