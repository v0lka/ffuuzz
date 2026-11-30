package grpcflow

import (
	"context"
	"errors"
	"testing"

	"ffuuzz/internal/model"
)

type interruptedReproduction struct {
	Replayer
	calls int
}

func (r *interruptedReproduction) Replay(ctx context.Context, schema *model.GRPCSchema, in model.GRPCReplayInput) (*model.GRPCReplayResult, error) {
	r.calls++
	if r.calls == 3 {
		return nil, context.DeadlineExceeded
	}
	return r.Replayer.Replay(ctx, schema, in)
}

// An attempt version advances even when fewer RPCs complete than last time.
func TestReproductionRevisionIndependentOfCallCount(t *testing.T) {
	service, _, target, input := fixture(t)
	ctx := context.Background()
	started, err := service.Start(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	waitCampaign(t, service, started.ID)
	rows, err := service.List(ctx, "finding", started.ID, 20, 0)
	if err != nil || len(rows) != 1 {
		t.Fatal("finding fixture unavailable", err)
	}
	id := rows[0].ID
	if ok, err := service.Reproduce(ctx, id, model.GRPCReplayTLS{}); err != nil || !ok {
		t.Fatal("initial reproduction failed", err)
	}
	first, err := service.Finding(ctx, id)
	if err != nil || first.ReproductionRevision != 1 || first.ReproductionCalls != 9 {
		t.Fatal("initial attempt identity missing", first, err)
	}
	service.replay = &interruptedReproduction{Replayer: target}
	if ok, err := service.Reproduce(ctx, id, model.GRPCReplayTLS{}); !errors.Is(err, context.DeadlineExceeded) || ok {
		t.Fatal("interrupted comparison changed result", ok, err)
	}
	second, err := service.Finding(ctx, id)
	if err != nil || second.ReproductionRevision != 2 || second.ReproductionCalls != 3 || second.Reproduced != nil {
		t.Fatal("short attempt did not replace measurements", second, err)
	}
}
