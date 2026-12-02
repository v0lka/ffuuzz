// Package grpcanomaly defines protocol-specific, control-backed criteria.
package grpcanomaly

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"ffuuzz/internal/model"
)

// Local limits, cancellation and unhealthy controls cannot prove a target anomaly.
func Healthy(r *model.GRPCReplayResult) bool {
	return r != nil && r.Stats.Attempts == 1 && r.Exchange.StatusCode == 0 && !r.ResponseDecodeError && !r.ResponseLimit && !r.InputIncomplete && r.FailureCode == ""
}
func Detect(control, candidate *model.GRPCReplayResult) []model.GRPCCriterion {
	if !Healthy(control) || candidate == nil || candidate.ResponseLimit || candidate.Stats.Attempts != 1 || candidate.FailureCode == "RETRIES_DISABLED" || candidate.FailureStage == model.GRPCFailureBeforeSend {
		return nil
	}
	var out []model.GRPCCriterion
	code := candidate.Exchange.StatusCode
	if code == 12 || code == 13 {
		out = append(out, model.GRPCCriterion{Kind: "GRPC_STATUS_CHANGE", StatusCode: code})
	}
	if (control.Exchange.ClientStreaming || control.Exchange.ServerStreaming) && len(control.Exchange.Responses) > 0 && (code == 14 || code == 15) {
		out = append(out, model.GRPCCriterion{Kind: "GRPC_STREAM_INTERRUPTION", StatusCode: code})
	}
	if candidate.ResponseDecodeError && code == 0 {
		out = append(out, model.GRPCCriterion{Kind: "GRPC_MALFORMED_RESPONSE"})
	}
	for _, pair := range [][2]map[string][][]byte{{control.Exchange.ResponseHeaders, candidate.Exchange.ResponseHeaders}, {control.Exchange.ResponseTrailers, candidate.Exchange.ResponseTrailers}} {
		for name, values := range pair[1] {
			name = strings.ToLower(name)
			if name != "authorization" && name != "proxy-authorization" && name != "set-cookie" && name != "x-api-key" && name != "x-auth-token" {
				continue
			}
			for _, value := range values {
				if len(value) == 0 {
					continue
				}
				existing := false
				for _, old := range pair[0][name] {
					if string(old) == string(value) {
						existing = true
					}
				}
				if !existing {
					digest := sha256.Sum256(value)
					out = append(out, model.GRPCCriterion{Kind: "GRPC_METADATA_DISCLOSURE", MetadataKey: name, ValueDigest: hex.EncodeToString(digest[:])})
					break
				}
			}
		}
	}
	return out
}

// Confirmation and reproduction require the exact original rule and status/digest.
func Matches(criterion model.GRPCCriterion, control, candidate *model.GRPCReplayResult) bool {
	for _, found := range Detect(control, candidate) {
		if found == criterion {
			return true
		}
	}
	return false
}
