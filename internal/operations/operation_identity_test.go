package operations

import (
	"context"
	"testing"
)

type panickingOperationArgs struct{}

func (panickingOperationArgs) MarshalJSON() ([]byte, error) { panic("encoding failed") }

// Pin the historical byte identity: normalized resource IDs must not alter persisted fingerprints.
func TestOperationIdentitySurvivesRuntimeBoundary(t *testing.T) {
	in := CampaignAction{CampaignID: "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA", RequestKey: "legacy-key"}
	for _, tc := range []struct {
		kind, fingerprint string
		reserved          bool
	}{
		{"start_campaign", "7233c3682c8e727b150ca96004f671645a28ab5d661aa1cde1face438048f216", true},
		{"stop_campaign", "0158ac2d508af537469344cd7c13736562f7a13e1ce0d336dca987e1f04bb715", false},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			o, err := newOperation(in.RequestKey, tc.kind, in)
			if err != nil {
				t.Fatal(err)
			}
			if o.Fingerprint != tc.fingerprint || o.KeyHash != "94eeb7bbe979dd0d2f0bb085172b76a1bc9e61789839480834a9bcb5aaf9c6ef" {
				t.Fatal("historical receipt identity changed", o)
			}
			if o.ResourceID != "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa" || (o.RunID != "") != tc.reserved || tc.reserved && o.RunID != o.ID {
				t.Fatal("resource or reserved run identity changed", o)
			}
		})
	}
}

// Moving interpretation outside the runtime must preserve cleanup even if encoding panics.
func TestSubmissionInputReleasedBeforeRuntimeHandoff(t *testing.T) {
	s := NewEphemeral(Config{})
	defer func() { _ = s.Close(context.Background()) }()
	released := 0
	func() {
		defer func() {
			if recover() == nil {
				t.Error("argument encoder did not panic")
			}
		}()
		_, _ = s.SubmitForResource(context.Background(), "lease", "fixture", panickingOperationArgs{}, "", "", func(context.Context) (string, any, error) {
			t.Error("invalid input reached the effect")
			return "", nil, nil
		}, func() { released++ })
	}()
	if released != 1 {
		t.Fatal("input lease was not released exactly once", released)
	}
}
