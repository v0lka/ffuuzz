package mcp

import (
	"context"

	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/operations"
)

type protoAction struct {
	RequestKey string              `json:"request_key"`
	Files      []grpcschema.Source `json:"files"`
}
type grpcSchemaInput struct {
	SchemaID string `json:"schema_id"`
	Limit    int    `json:"limit,omitempty"`
	Offset   int    `json:"offset,omitempty"`
}

// Schema import is local compilation; it never connects to a gRPC target.
func (s *Server) grpcTools() {
	add(s, "replay_grpc", "Execute a unary or finite streaming gRPC call using an imported schema and explicit target. For streams set stream=true; at most 32 input/output messages and 4 MiB per direction. Requires request_key; poll get_operation_status. Shares process RPS/concurrency limits. Optional record=true retains private evidence. Results contain status and counters, without message contents. Can change target state. Request cancellation does not stop an accepted job.", false, func(ctx context.Context, in operations.GRPCReplayAction) (any, error) {
		return s.gRPCOps.StartGRPCReplay(ctx, in)
	})
	// Native jobs retain durable request identities across both public transports.
	add(s, "discover_grpc", "Discover a target through bounded v1/v1alpha server reflection and persist its protobuf catalog. Explicit target/TLS/auth only. Requires request_key; poll get_operation_status. Performs network RPCs under the shared traffic budget.", false, func(ctx context.Context, in operations.GRPCDiscoveryAction) (any, error) {
		return s.gRPCOps.DiscoverGRPC(ctx, in)
	})
	add(s, "start_grpc_campaign", "Start bounded protobuf mutation work from a schema and request or a captured recording. Includes controls and majority confirmation; findings are protocol anomalies, not proof of exploitation. max_rpcs includes controls and confirmations. Requires request_key; poll operation for campaign ID, then get_grpc_campaign. Can change target state.", false, func(ctx context.Context, in operations.GRPCCampaignAction) (any, error) {
		return s.gRPCOps.StartGRPCCampaign(ctx, in)
	})
	add(s, "stop_grpc_campaign", "Cancel one accepted native gRPC run by id. request_key may be omitted or empty on the reserved run-control path, but cannot be null. Nonempty keys retain legacy retry and conflict checks. The receipt confirms cancellation intent; observe the campaign until terminal.", false, func(ctx context.Context, in operations.GRPCStopAction) (any, error) {
		return s.gRPCOps.StopGRPCCampaign(ctx, in)
	})
	add(s, "reproduce_grpc_finding", "Recheck the exact saved gRPC criterion with three control/candidate/control rounds and fresh inline TLS credentials. Requires request_key; performs up to nine RPCs under the shared traffic budget. Can change target state.", false, func(ctx context.Context, in operations.GRPCIDAction) (any, error) {
		return s.gRPCOps.ReproduceGRPC(ctx, in)
	})
	add(s, "replay_grpc_recording", "Replay a complete saved native recording, retaining a new recording. Raw evidence is used privately. Optional schema_id and fresh inline TLS. Requires request_key; can change target state.", false, func(ctx context.Context, in operations.GRPCRecordingAction) (any, error) {
		return s.gRPCOps.ReplayGRPCRecording(ctx, in)
	})
	for _, kind := range []string{"campaign", "recording", "finding"} {
		add(s, "get_grpc_"+kind, "Read a bounded redacted native gRPC "+kind+" by id; message bytes and metadata values are omitted.", true, func(ctx context.Context, in grpcObjectInput) (any, error) {
			return s.gRPCOps.GRPCObject(ctx, kind, in.ID)
		})
	}
	add(s, "list_grpc_history", "List native recordings, campaigns or findings. kind must be recording, campaign or finding; optional campaign_id filters findings. limit 1–50, offset at most 1000000. Responses omit raw evidence.", true, func(ctx context.Context, in operations.GRPCPage) (any, error) { return s.gRPCOps.ListGRPC(ctx, in) })
	add(s, "import_proto", "Compile and persist explicitly supplied proto2/proto3 files (32 files, 128 KiB/file, 512 KiB total source). No server paths, remote imports or generated code. Requires at least one RPC. Returns an operation receipt; poll get_operation_status, then get_grpc_schema with resource_id. Does not create HTTP recordings or start replay.", false, func(ctx context.Context, in protoAction) (any, error) {
		if previous, err := s.jobsOps.LookupRequest(ctx, in.RequestKey, "import_proto", in); err != nil || previous != nil {
			return previous, err
		}
		input := grpcschema.Input{Files: in.Files}
		if err := operations.ValidateProto(ctx, input); err != nil {
			return nil, err
		}
		return s.jobsOps.SubmitResult(ctx, in.RequestKey, "import_proto", in, func(job context.Context) (string, any, error) {
			result, err := s.gRPCOps.ImportProto(job, input)
			if err != nil {
				return "", nil, err
			}
			return result.Schema.ID, result, nil
		})
	})
	add(s, "get_grpc_schema", "Read a bounded method catalog with protobuf input/output types and streaming flags; no source, descriptor options or message contents.", true, func(ctx context.Context, in grpcSchemaInput) (any, error) {
		return s.gRPCOps.GRPCSchema(ctx, in.SchemaID, in.Limit, in.Offset)
	})
}

type grpcObjectInput struct {
	ID string `json:"id"`
}
