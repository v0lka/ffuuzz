package grpcflow

import (
	"slices"

	"ffuuzz/internal/model"
	grpcmutate "ffuuzz/internal/mutate/grpc"
)

// Persist resolved campaign settings, without retaining replay credentials or payloads.
func runManifest(id string, schema *model.GRPCSchema, in model.GRPCCampaignInput, payloads [][]byte) *model.GRPCRunManifest {
	operators := in.Operators
	if len(operators) == 0 {
		operators = grpcmutate.Operators
	}
	bytes := 0
	for _, payload := range payloads {
		bytes += len(payload)
	}
	return &model.GRPCRunManifest{
		ID: id, ConfigVersion: model.GRPCRunConfigVersion, AlgorithmVersion: model.GRPCRunAlgorithmVersion,
		Seed: in.Seed, SchemaDigest: schema.Digest, RecordingID: in.RecordingID,
		Operators: slices.Clone(operators), MaxTests: in.MaxTests, MaxRPCs: in.MaxRPCs,
		DurationSec: in.DurationSec, RPS: in.RPS, ConfirmRuns: in.ConfirmRuns,
		Stream: in.Request.Stream, RequestMessages: len(payloads), RequestBytes: bytes,
	}
}
