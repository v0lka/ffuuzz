package mcp

import (
	"context"
	"strings"
	"testing"
)

// Existing receipts retain their original argument fingerprint after normalization.
func TestUUIDNormalizationPreservesExistingReceipt(t *testing.T) {
	s, _, _, _ := fixture(t)
	c := client(t, s)
	in := CampaignAction{CampaignID: strings.ToUpper("aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"), RequestKey: "legacy-stop-receipt"}
	old, err := testService(s).Submit(context.Background(), in.RequestKey, "stop_campaign", in, func(context.Context) (string, error) {
		return in.CampaignID, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	waitOperation(t, c, old.ID)
	if retried := output(t, call(t, c, "stop_campaign", in)); retried["id"] != old.ID {
		t.Fatal("normalization changed a historical receipt", retried)
	}
}
