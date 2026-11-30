package operations

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"

	"ffuuzz/internal/model"
)

// Reserved run cancellation needs no new key. TLS remains accepted for legacy
// keyed receipts, although cancellation itself does not use TLS credentials.
type GRPCStopAction struct {
	RequestKey string              `json:"request_key,omitempty"`
	ID         string              `json:"id"`
	TLS        model.GRPCReplayTLS `json:"tls,omitempty"`
}

// Keep omission and empty strings valid without silently treating null as empty.
// A custom decoder must retain strict unknown-field checks, including nested TLS.
func (in *GRPCStopAction) UnmarshalJSON(data []byte) error {
	invalid := errors.New("invalid gRPC stop action")
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return invalid
	}
	type plain GRPCStopAction
	var next plain
	wire := struct {
		*plain
		RequestKey json.RawMessage `json:"request_key"`
	}{plain: &next}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return invalid
	}
	if _, err := decoder.Token(); err != io.EOF {
		return invalid
	}
	if key := bytes.TrimSpace(wire.RequestKey); len(key) > 0 && (key[0] != '"' || json.Unmarshal(key, &next.RequestKey) != nil) {
		return invalid
	}
	*in = GRPCStopAction(next)
	return nil
}

func (s *GRPCService) StopGRPCCampaign(ctx context.Context, in GRPCStopAction) (*Operation, error) {
	// Keep the original encoding, TLS and raw UUID spelling for keyed history.
	args := GRPCIDAction{RequestKey: in.RequestKey, ID: in.ID, TLS: in.TLS}
	if err := grpcInputSize(args); err != nil {
		return nil, err
	}
	if in.RequestKey != "" || !s.coordinator.RunStopEnabled() {
		if old, err := s.coordinator.LookupRequest(ctx, in.RequestKey, "stop_grpc_campaign", args); err != nil || old != nil {
			return old, err
		}
	}
	if s.coordinator.RunStopEnabled() {
		return s.coordinator.RequestRunStop(ctx, RunStopInput{Kind: "grpc", ResourceID: in.ID, RunID: in.ID})
	}
	// Ephemeral integrations retain the existing keyed operation fallback.
	id, err := NormalizeID(in.ID)
	if err != nil {
		return nil, err
	}
	if s.cfg.GRPCFlow == nil {
		return nil, Fail("UNAVAILABLE", "gRPC campaigns are unavailable", KindUnavailable)
	}
	return s.coordinator.SubmitResult(ctx, in.RequestKey, "stop_grpc_campaign", args, func(job context.Context) (string, any, error) {
		r, err := s.cfg.GRPCFlow.Stop(job, id)
		return id, r, grpcReplayError(err)
	})
}
