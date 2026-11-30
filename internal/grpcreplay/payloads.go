package grpcreplay

import (
	"context"
	"ffuuzz/internal/model"
)

// Payloads prepares immutable seeds locally before a campaign can be accepted.
func (c *Client) Payloads(ctx context.Context, schema *model.GRPCSchema, in model.GRPCReplayInput) ([][]byte, error) {
	p, err := prepare(ctx, schema, in)
	if err != nil {
		return nil, err
	}
	return p.payloads, nil
}
