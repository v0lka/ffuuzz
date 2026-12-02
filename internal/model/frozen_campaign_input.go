package model

import (
	"context"
	"errors"
)

// FrozenCampaignRunAlgorithmVersion records execution with an exact target mask.
// Ordinary retained-input repetition cannot recover that mask and rejects it.
const FrozenCampaignRunAlgorithmVersion = "http-targeted-scheduler/1"

var ErrInvalidFrozenCampaignInput = errors.New("invalid frozen campaign input")

// FrozenMutationTarget addresses an entry in a retained recording, never an
// endpoint pattern or the recording's arbitrary captured request identifier.
type FrozenMutationTarget struct {
	RecordingID   string
	ExchangeIndex int
}

// FrozenCampaignInput is trusted application metadata. Read verifies and emits
// durable inputs in RecordingIDs order; it never reloads mutable recordings.
// These private bytes and callbacks are not part of any transport request.
type FrozenCampaignInput struct {
	CampaignID   string
	ConfigSHA256 string
	SnapshotID   string
	SHA256       string
	RecordingIDs []string
	Targets      []FrozenMutationTarget
	Read         func(context.Context, func(RecordingSession) error) error
}

type frozenCampaignInputKey struct{}

func cloneFrozenCampaignInput(input FrozenCampaignInput) FrozenCampaignInput {
	input.RecordingIDs = append([]string(nil), input.RecordingIDs...)
	input.Targets = append([]FrozenMutationTarget(nil), input.Targets...)
	return input
}

// WithFrozenCampaignInput binds only a server-created immutable selection.
func WithFrozenCampaignInput(ctx context.Context, input FrozenCampaignInput) context.Context {
	return context.WithValue(ctx, frozenCampaignInputKey{}, cloneFrozenCampaignInput(input))
}

func FrozenCampaignInputFromContext(ctx context.Context) (FrozenCampaignInput, bool) {
	input, exists := ctx.Value(frozenCampaignInputKey{}).(FrozenCampaignInput)
	return cloneFrozenCampaignInput(input), exists
}

// CopyFrozenCampaignInput retains selected execution metadata across detached
// operation contexts without copying the submitting observer's cancellation.
func CopyFrozenCampaignInput(dst, src context.Context) context.Context {
	if input, exists := FrozenCampaignInputFromContext(src); exists {
		return WithFrozenCampaignInput(dst, input)
	}
	return dst
}
