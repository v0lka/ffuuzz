package grpcanomaly

import (
	"testing"

	"ffuuzz/internal/model"
)

func result(code int32) *model.GRPCReplayResult {
	return &model.GRPCReplayResult{Exchange: model.GRPCExchange{StatusCode: code}, Stats: model.GRPCReplayStats{Attempts: 1}}
}

// Only stable remote differences can satisfy an exact protocol criterion.
func TestProtocolCriteriaAndLocalFailureExclusions(t *testing.T) {
	control := result(0)
	for _, code := range []int32{12, 13} {
		candidate := result(code)
		found := Detect(control, candidate)
		if len(found) != 1 || found[0].Kind != "GRPC_STATUS_CHANGE" || found[0].StatusCode != code || !Matches(found[0], control, candidate) {
			t.Fatal(found)
		}
		changed := found[0]
		changed.StatusCode = 2
		if Matches(changed, control, candidate) {
			t.Fatal("different status matched")
		}
	}
	for _, code := range []int32{0, 1, 2, 3, 4, 5, 7, 8, 14, 16} {
		if found := Detect(control, result(code)); len(found) != 0 {
			t.Fatal(code, found)
		}
	}
	for _, modify := range []func(*model.GRPCReplayResult){func(r *model.GRPCReplayResult) { r.ResponseLimit = true }, func(r *model.GRPCReplayResult) { r.FailureCode = "RETRIES_DISABLED" }, func(r *model.GRPCReplayResult) { r.Stats.Attempts = 0 }} {
		candidate := result(13)
		modify(candidate)
		if len(Detect(control, candidate)) != 0 {
			t.Fatal("local failure became finding")
		}
	}
	if len(Detect(result(13), result(13))) != 0 || len(Detect(nil, result(13))) != 0 || len(Detect(control, nil)) != 0 {
		t.Fatal("unhealthy control accepted")
	}
	candidate := result(0)
	candidate.ResponseDecodeError = true
	if found := Detect(control, candidate); len(found) != 1 || found[0].Kind != "GRPC_MALFORMED_RESPONSE" {
		t.Fatal(found)
	}
	control.Exchange.ServerStreaming = true
	control.Exchange.Responses = []model.GRPCMessage{{Payload: []byte{1}}}
	if found := Detect(control, result(14)); len(found) != 1 || found[0].Kind != "GRPC_STREAM_INTERRUPTION" {
		t.Fatal(found)
	}
}

func TestMetadataCriterionUsesDigestAndFreshControls(t *testing.T) {
	control, candidate := result(0), result(0)
	candidate.Exchange.ResponseHeaders = map[string][][]byte{"authorization": {[]byte("PRIVATE_AUTH")}, "x-public": {[]byte("value")}}
	found := Detect(control, candidate)
	if len(found) != 1 || found[0].Kind != "GRPC_METADATA_DISCLOSURE" || len(found[0].ValueDigest) != 64 {
		t.Fatal(found)
	}
	candidate.Exchange.ResponseHeaders["authorization"][0] = []byte("CHANGED_AUTH")
	if Matches(found[0], control, candidate) {
		t.Fatal("different metadata value matched")
	}
	control.Exchange.ResponseHeaders = candidate.Exchange.ResponseHeaders
	if len(Detect(control, candidate)) != 0 {
		t.Fatal("unchanged metadata reported")
	}
}

func TestFailureStageSeparatesTransportAndRemoteRPCFailures(t *testing.T) {
	control := result(0)
	control.Exchange.ServerStreaming = true
	control.Exchange.Responses = []model.GRPCMessage{{Payload: []byte{}}}
	for _, test := range []struct {
		stage model.GRPCFailureStage
		code  int32
		kind  string
	}{
		{model.GRPCFailureBeforeSend, 14, ""},
		{model.GRPCFailureBeforeSend, 13, ""},
		{model.GRPCFailureAfterSend, 13, "GRPC_STATUS_CHANGE"},
		{model.GRPCFailureAfterSend, 14, "GRPC_STREAM_INTERRUPTION"},
		{model.GRPCFailureAfterSend, 15, "GRPC_STREAM_INTERRUPTION"},
	} {
		candidate := result(test.code)
		candidate.FailureCode, candidate.FailureStage = "RPC_FAILED", test.stage
		found := Detect(control, candidate)
		if test.kind == "" {
			if len(found) != 0 {
				t.Fatal("pre-send failure became an anomaly", found)
			}
		} else if len(found) != 1 || found[0].Kind != test.kind || !Matches(found[0], control, candidate) {
			t.Fatal("remote RPC failure was discarded", test, found)
		}
	}
	control.InputIncomplete = true
	if Healthy(control) || len(Detect(control, result(13))) != 0 {
		t.Fatal("incomplete input became a healthy control")
	}
}
