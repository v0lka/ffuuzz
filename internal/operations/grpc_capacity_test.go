package operations

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/model"
)

type capacityRejectedGRPCFlow struct {
	GRPCFlow
	calls atomic.Int32
}

func (*capacityRejectedGRPCFlow) Check(context.Context, model.GRPCCampaignInput) error {
	return nil
}

func (f *capacityRejectedGRPCFlow) Start(context.Context, model.GRPCCampaignInput) (*model.GRPCCampaign, error) {
	f.calls.Add(1)
	return nil, fmt.Errorf("PRIVATE_CAPACITY_DETAIL: %w", model.ErrResourceLimit)
}

func (f *capacityRejectedGRPCFlow) Reproduce(context.Context, string, model.GRPCReplayTLS) (bool, error) {
	f.calls.Add(1)
	return false, fmt.Errorf("PRIVATE_CAPACITY_DETAIL: %w", model.ErrResourceLimit)
}

// A rejected accepted action keeps its failure receipt: freeing capacity does
// not authorize resending the same potentially mutation-capable command.
func TestGRPCFlowCapacityRefusalKeepsReceipt(t *testing.T) {
	for _, action := range []string{"start", "reproduce"} {
		t.Run(action, func(t *testing.T) {
			flow := &capacityRejectedGRPCFlow{}
			service := NewEphemeral(Config{GRPCFlow: flow})
			t.Cleanup(func() { _ = service.Close(context.Background()) })
			submit := func() (*Operation, error) {
				if action == "start" {
					return service.StartGRPCCampaign(context.Background(), GRPCCampaignAction{RequestKey: "capacity-start"})
				}
				return service.ReproduceGRPC(context.Background(), GRPCIDAction{RequestKey: "capacity-reproduce", ID: canonicalCampaignID})
			}
			accepted, err := submit()
			if err != nil {
				t.Fatal("capacity refusal lost the accepted receipt", err)
			}
			finished := awaitGRPCOperation(t, service, accepted.ID)
			if finished.Status != "FAILED" || finished.ErrorCode != "RESOURCE_LIMIT" {
				t.Fatalf("capacity refusal lost its public reason: %+v", finished)
			}
			if strings.Contains(string(finished.Result), "PRIVATE_") {
				t.Fatal("private flow details entered the receipt")
			}
			retry, err := submit()
			if err != nil || retry.ID != accepted.ID || retry.Status != "FAILED" || retry.ErrorCode != "RESOURCE_LIMIT" {
				t.Fatal("retry lost the original failure receipt", retry, err)
			}
			if flow.calls.Load() != 1 {
				t.Fatal("receipt retry repeated the action", flow.calls.Load())
			}
		})
	}
}

func TestGRPCResourceLimitMappingPreservesSafeBoundary(t *testing.T) {
	for _, cause := range []error{model.ErrResourceLimit, fmt.Errorf("PRIVATE_CAPACITY_DETAIL: %w", model.ErrResourceLimit)} {
		public := PublicError(grpcReplayError(cause))
		if public.Code != "RESOURCE_LIMIT" || public.Kind != KindBusy || strings.Contains(public.Error(), "PRIVATE_") {
			t.Fatal("capacity failure was not a safe busy outcome", public)
		}
	}
	// Unknown diagnostics keep the existing masked fallback.
	public := PublicError(grpcReplayError(fmt.Errorf("PRIVATE_UNKNOWN_DETAIL")))
	if public.Code != "OPERATION_FAILED" || public.Kind != KindInternal || strings.Contains(public.Error(), "PRIVATE_") {
		t.Fatal("unknown flow details crossed the public boundary", public)
	}
}
