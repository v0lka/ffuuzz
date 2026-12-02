package operations

import (
	"context"
	"encoding/base64"

	"ffuuzz/internal/model"
)

type GRPCRecordingAction struct {
	RequestKey string              `json:"request_key"`
	ID         string              `json:"id"`
	SchemaID   string              `json:"schema_id,omitempty"`
	TLS        model.GRPCReplayTLS `json:"tls,omitempty"`
}

// An explicit action can replay private evidence without exposing its bytes.
func (s *GRPCService) ReplayGRPCRecording(ctx context.Context, in GRPCRecordingAction) (*Operation, error) {
	if err := grpcInputSize(in); err != nil {
		return nil, err
	}
	const kind = "replay_grpc_recording"
	if old, err := s.coordinator.LookupRequest(ctx, in.RequestKey, kind, in); err != nil || old != nil {
		return old, err
	}
	id, err := NormalizeID(in.ID)
	if err != nil {
		return nil, err
	}
	if s.cfg.GRPCFlow == nil {
		return nil, Fail("UNAVAILABLE", "gRPC recordings are unavailable", KindUnavailable)
	}
	r, err := s.cfg.GRPCFlow.Recording(ctx, id)
	if err != nil {
		return nil, grpcReplayError(err)
	}
	if r == nil {
		return nil, Fail("NOT_FOUND", "gRPC recording not found", KindNotFound)
	}
	if r.Incomplete {
		return nil, Fail("INCOMPLETE_RECORDING", "incomplete RPC cannot be replayed", KindConflict)
	}
	request := model.GRPCReplayInput{SchemaID: r.Exchange.SchemaID, TargetURL: r.TargetURL, Method: r.Exchange.Method, TLS: in.TLS, Stream: r.Exchange.ClientStreaming || r.Exchange.ServerStreaming || len(r.Exchange.Requests) != 1, Metadata: map[string][]string{}}
	request.Messages = []model.GRPCMessageInput{}
	if in.SchemaID != "" {
		request.SchemaID = in.SchemaID
	}
	for key, values := range r.Exchange.RequestMetadata {
		for _, value := range values {
			v := string(value)
			if len(key) > 4 && key[len(key)-4:] == "-bin" {
				v = base64.StdEncoding.EncodeToString(value)
			}
			request.Metadata[key] = append(request.Metadata[key], v)
		}
	}
	for _, message := range r.Exchange.Requests {
		value := base64.StdEncoding.EncodeToString(message.Payload)
		request.Messages = append(request.Messages, model.GRPCMessageInput{PayloadB64: &value})
	}
	if !request.Stream && len(request.Messages) == 1 {
		request.PayloadB64 = request.Messages[0].PayloadB64
		request.Messages = nil
	}
	return s.startGRPCReplay(ctx, GRPCReplayAction{RequestKey: in.RequestKey, Request: request, Record: true}, kind, in)
}
