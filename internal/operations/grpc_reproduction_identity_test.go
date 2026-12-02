package operations

import (
	"context"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

type canonicalReproductionFlow struct {
	GRPCFlow
	called chan string
}

func (f canonicalReproductionFlow) Reproduce(_ context.Context, id string, _ model.GRPCReplayTLS) (bool, error) {
	f.called <- id
	return true, nil
}

// Receipt retries retain their original arguments while execution uses canonical IDs.
func TestGRPCReproductionNormalizesUUIDAndRetainsReceipt(t *testing.T) {
	flow := canonicalReproductionFlow{called: make(chan string, 2)}
	s := NewEphemeral(Config{GRPCFlow: flow})
	defer func() { _ = s.Close(context.Background()) }()
	in := GRPCIDAction{RequestKey: "canonical-grpc-reproduction", ID: strings.ToUpper(canonicalCampaignID)}
	o, err := s.ReproduceGRPC(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	finished := awaitGRPCOperation(t, s, o.ID)
	if finished.Status != "COMPLETED" || finished.ResourceID != canonicalCampaignID || <-flow.called != canonicalCampaignID {
		t.Fatal("reproduction used a noncanonical resource", finished)
	}
	retry, err := s.ReproduceGRPC(context.Background(), in)
	if err != nil || retry.ID != o.ID {
		t.Fatal("same command lost its receipt", retry, err)
	}
	select {
	case id := <-flow.called:
		t.Fatal("receipt retry repeated target work", id)
	default:
	}
}
