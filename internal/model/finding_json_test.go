package model

import (
	"encoding/json"
	"testing"
)

// Public serialization must preserve the omission marker on subsequent reads.
func TestPublicCaptureOmissionSurvivesRoundTrip(t *testing.T) {
	for _, capture := range []ResponseCapture{{BodyB64: "c2VjcmV0"}, {BodyOmitted: true}} {
		first := publicCapture(&capture)
		data, err := json.Marshal(first)
		if err != nil {
			t.Fatal(err)
		}
		var decoded ResponseCapture
		if err := json.Unmarshal(data, &decoded); err != nil {
			t.Fatal(err)
		}
		second := publicCapture(&decoded)
		if !first.BodyOmitted || !second.BodyOmitted || second.BodyB64 != "" {
			t.Fatal(first, second)
		}
		if capture.BodyB64 != "" && capture.BodyOmitted {
			t.Fatal("source evidence changed")
		}
	}
}
