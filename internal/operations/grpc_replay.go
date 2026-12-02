package operations

import (
	"context"
	"errors"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/jobruntime"
)

const MaxGRPCReplayInputBytes = 8 << 20

// CLI supplies replay infrastructure; operations depend only on this contract.
type GRPCReplayer interface {
	Check(context.Context, *model.GRPCSchema, model.GRPCReplayInput) error
	Replay(context.Context, *model.GRPCSchema, model.GRPCReplayInput) (*model.GRPCReplayResult, error)
}
type GRPCReplayAction struct {
	RequestKey string                `json:"request_key"`
	Request    model.GRPCReplayInput `json:"request"`
	Record     bool                  `json:"record,omitempty"`
}

// Public results intentionally omit arbitrary protobuf data and remote messages.
type GRPCReplayView struct {
	SchemaID            string                `json:"schema_id"`
	Method              string                `json:"method"`
	StatusCode          int32                 `json:"status_code"`
	StatusName          string                `json:"status_name"`
	DurationMs          int64                 `json:"duration_ms"`
	QueueWaitMs         int64                 `json:"queue_wait_ms"`
	RequestBytes        int                   `json:"request_bytes"`
	ResponseBytes       int                   `json:"response_bytes"`
	ResponseDecodeError bool                  `json:"response_decode_error"`
	FailureCode         string                `json:"failure_code,omitempty"`
	Stats               model.GRPCReplayStats `json:"stats"`
	Redacted            bool                  `json:"redacted"`
	RecordingID         string                `json:"recording_id,omitempty"`
	ResponseLimit       bool                  `json:"response_limit"`
	ClientStreaming     bool                  `json:"client_streaming"`
	ServerStreaming     bool                  `json:"server_streaming"`
	RequestMessages     int                   `json:"request_messages"`
	ResponseMessages    int                   `json:"response_messages"`
}

func grpcReplayError(err error) error {
	switch {
	case errors.Is(err, model.ErrGRPCInput):
		return Fail("INVALID_GRPC_INPUT", "invalid target, metadata or protobuf request", KindInvalid)
	case errors.Is(err, model.ErrGRPCNotFound):
		return Fail("NOT_FOUND", "gRPC history object not found", KindNotFound)
	case errors.Is(err, model.ErrGRPCSchema):
		return Fail("INVALID_GRPC_METHOD", "schema or RPC method is unavailable", KindInvalid)
	case errors.Is(err, model.ErrGRPCStreaming):
		return Fail("GRPC_STREAMING_UNSUPPORTED", "set stream=true for a streaming RPC method", KindUnprocessable)
	case errors.Is(err, model.ErrGRPCLimit):
		return Fail("GRPC_LIMIT", "gRPC replay input exceeds allowed limits", KindTooLarge)
	case errors.Is(err, model.ErrGRPCTLS):
		return Fail("INVALID_GRPC_TLS", "invalid inline CA or client certificate configuration", KindInvalid)
	case errors.Is(err, model.ErrGRPCUnavailable):
		return Fail("UNAVAILABLE", "gRPC replay is unavailable", KindUnavailable)
	case errors.Is(err, model.ErrResourceLimit):
		return Fail("RESOURCE_LIMIT", "gRPC execution capacity reached", KindBusy)
	default:
		return err
	}
}

// Durable request keys prevent resending a mutation-capable unary RPC on retry.
func (s *GRPCService) StartGRPCReplay(ctx context.Context, in GRPCReplayAction) (*Operation, error) {
	return s.startGRPCReplay(ctx, in, "replay_grpc", in)
}

func (s *GRPCService) startGRPCReplay(ctx context.Context, in GRPCReplayAction, kind string, identity any) (*Operation, error) {
	if err := grpcInputSize(in); err != nil {
		return nil, err
	}
	if previous, err := s.coordinator.LookupRequest(ctx, in.RequestKey, kind, identity); err != nil || previous != nil {
		return previous, err
	}
	schemaID, err := NormalizeID(in.Request.SchemaID)
	if err != nil {
		return nil, err
	}
	// The receipt keeps the original arguments; only execution uses canonical IDs.
	in.Request.SchemaID = schemaID
	if s.cfg.GRPCSchemas == nil || s.cfg.GRPCReplayer == nil {
		return nil, Fail("UNAVAILABLE", "gRPC replay is unavailable", KindUnavailable)
	}
	if in.Record && s.cfg.GRPCFlow == nil {
		return nil, Fail("UNAVAILABLE", "gRPC recording storage is unavailable", KindUnavailable)
	}
	checkCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	schema, err := s.cfg.GRPCSchemas.GetByID(checkCtx, in.Request.SchemaID)
	if err != nil {
		return nil, err
	}
	if schema == nil {
		return nil, Fail("NOT_FOUND", "gRPC schema not found", KindNotFound)
	}
	if err := s.cfg.GRPCReplayer.Check(checkCtx, schema, in.Request); err != nil {
		return nil, grpcReplayError(err)
	}
	return s.coordinator.SubmitResult(ctx, in.RequestKey, kind, identity, func(job context.Context) (string, any, error) {
		job, finish, err := s.coordinator.Tasks.Begin(job, "grpc_replay", 4, 90*time.Second)
		if err != nil {
			return "", nil, jobruntime.TaskError(err,
				Fail("UNAVAILABLE", "service is shutting down", KindUnavailable),
				Fail("BUSY", "gRPC replay capacity reached", KindBusy))
		}
		defer finish()
		result, err := s.cfg.GRPCReplayer.Replay(job, schema, in.Request)
		if err != nil {
			return "", nil, grpcReplayError(err)
		}
		if result == nil {
			return "", nil, Fail("OPERATION_FAILED", "gRPC replay produced no result", KindInternal)
		}
		view := replayView(result)
		if in.Record {
			record, err := s.cfg.GRPCFlow.Record(job, in.Request.TargetURL, result)
			if err != nil {
				return "", nil, err
			}
			view.RecordingID = record.ID
		}
		return schema.ID, view, nil
	})
}

func replayView(result *model.GRPCReplayResult) GRPCReplayView {
	ex := result.Exchange
	names := [...]string{"OK", "CANCELED", "UNKNOWN", "INVALID_ARGUMENT", "DEADLINE_EXCEEDED", "NOT_FOUND", "ALREADY_EXISTS", "PERMISSION_DENIED", "RESOURCE_EXHAUSTED", "FAILED_PRECONDITION", "ABORTED", "OUT_OF_RANGE", "UNIMPLEMENTED", "INTERNAL", "UNAVAILABLE", "DATA_LOSS", "UNAUTHENTICATED"}
	name := "UNKNOWN"
	if ex.StatusCode >= 0 && int(ex.StatusCode) < len(names) {
		name = names[ex.StatusCode]
	}
	size := 0
	for _, message := range ex.Requests {
		size += len(message.Payload)
	}
	// Future replay implementations cannot turn diagnostics into public messages.
	failure := result.FailureCode
	switch failure {
	case "", "RPC_FAILED", "MISSING_RESPONSE", "RETRIES_DISABLED", "RESPONSE_LIMIT":
	default:
		failure = "RPC_FAILED"
	}
	return GRPCReplayView{SchemaID: ex.SchemaID, Method: ex.Method, StatusCode: ex.StatusCode, StatusName: name, DurationMs: ex.DurationMs, QueueWaitMs: result.QueueWaitMs, RequestBytes: size, ResponseBytes: result.ResponseBytes, ResponseDecodeError: result.ResponseDecodeError, FailureCode: failure, Stats: result.Stats, Redacted: true, ResponseLimit: result.ResponseLimit, ClientStreaming: ex.ClientStreaming, ServerStreaming: ex.ServerStreaming, RequestMessages: len(ex.Requests), ResponseMessages: len(ex.Responses)}
}
