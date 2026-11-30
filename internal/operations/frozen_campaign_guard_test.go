package operations

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/traffic"
)

type frozenOwnershipKey struct{}

type frozenGuardCampaignStore struct {
	CampaignStore
	create func(context.Context, model.Campaign) error
}

func (s frozenGuardCampaignStore) Create(ctx context.Context, campaign model.Campaign) error {
	return s.create(ctx, campaign)
}

func (frozenGuardCampaignStore) GetByID(_ context.Context, id string) (*model.Campaign, error) {
	return &model.Campaign{ID: id, Status: model.CampaignCreated, RecordingIDs: []string{}, Config: creationConfig()}, nil
}

type frozenGuardRunner struct {
	start func(context.Context, *model.Campaign) error
}

func (r frozenGuardRunner) StartCampaign(ctx context.Context, campaign *model.Campaign) error {
	return r.start(ctx, campaign)
}
func (frozenGuardRunner) StopCampaign(context.Context, string) error { return nil }

func frozenCreateCommand() FrozenCampaignCreate {
	return FrozenCampaignCreate{RequestKey: "guarded-frozen-create", Name: "task-owned", InputRef: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", InputSHA256: strings.Repeat("a", 64), Config: creationConfig()}
}

func TestFrozenCampaignCreateCommitsReceiptAndOwnershipBeforeEffect(t *testing.T) {
	ledger := NewMemoryLedger()
	entered, release := make(chan struct{}), make(chan struct{})
	var prepared, created atomic.Int32
	store := frozenGuardCampaignStore{create: func(ctx context.Context, campaign model.Campaign) error {
		created.Add(1)
		if ctx.Value(frozenOwnershipKey{}) != campaign.ID || len(campaign.RecordingIDs) != 0 {
			t.Error("campaign was written without owned identity or mutable sources were linked", campaign)
		}
		return nil
	}}
	service := NewEphemeral(Config{Ledger: ledger, Campaigns: store})
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	guard := func(ctx context.Context, accepted Operation) (context.Context, error) {
		prepared.Add(1)
		stored, err := ledger.Get(ctx, accepted.ID)
		if err != nil || stored == nil || stored.ResourceID != accepted.ResourceID || stored.Status != "QUEUED" || accepted.RunID != "" {
			t.Error("ownership callback ran before its durable receipt", stored, err)
		}
		close(entered)
		select {
		case <-release:
			return context.WithValue(ctx, frozenOwnershipKey{}, accepted.ResourceID), nil
		case <-ctx.Done():
			return ctx, ctx.Err()
		}
	}
	receipt, err := service.SubmitFrozenCampaignCreate(context.Background(), frozenCreateCommand(), guard)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("ownership callback did not begin")
	}
	for range 8 {
		retry, err := service.SubmitFrozenCampaignCreate(context.Background(), frozenCreateCommand(), guard)
		if err != nil || retry.ID != receipt.ID || retry.ResourceID != receipt.ResourceID {
			t.Fatal("retry did not retain its planned campaign", retry, err)
		}
	}
	if created.Load() != 0 || prepared.Load() != 1 {
		t.Fatal("campaign effect overtook ownership or callback repeated", created.Load(), prepared.Load())
	}
	close(release)
	if done := awaitGRPCOperation(t, service, receipt.ID); done.Status != "COMPLETED" || done.ResourceID != receipt.ResourceID || created.Load() != 1 {
		t.Fatal("accepted create did not commit exactly once", done, created.Load())
	}
}

func TestBoundCampaignStartOwnsReservedRunBeforeRunner(t *testing.T) {
	ledger := NewMemoryLedger()
	var prepared, started atomic.Int32
	var ownedRun atomic.Value
	store := frozenGuardCampaignStore{}
	runner := frozenGuardRunner{start: func(ctx context.Context, campaign *model.Campaign) error {
		started.Add(1)
		input, exists := model.FrozenCampaignInputFromContext(ctx)
		if !exists || input.CampaignID != campaign.ID || model.CampaignRunID(ctx) != ownedRun.Load() || ctx.Value(frozenOwnershipKey{}) != ownedRun.Load() || traffic.HTTPGuardFromContext(ctx) == nil {
			t.Error("runner entered without exact owned run/frozen inputs/HTTP guard", input, model.CampaignRunID(ctx))
		}
		return nil
	}}
	service := NewEphemeral(Config{Ledger: ledger, Campaigns: store, Runner: runner})
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	guard := func(ctx context.Context, accepted Operation) (context.Context, error) {
		prepared.Add(1)
		stored, err := ledger.Get(ctx, accepted.ID)
		if err != nil || stored == nil || accepted.RunID != accepted.ID || stored.RunID != accepted.RunID || model.CampaignRunID(ctx) != accepted.RunID || started.Load() != 0 {
			t.Error("run identity was not reserved before ownership", stored, err)
		}
		ownedRun.Store(accepted.RunID)
		ctx = context.WithValue(ctx, frozenOwnershipKey{}, accepted.RunID)
		ctx = model.WithFrozenCampaignInput(ctx, model.FrozenCampaignInput{CampaignID: accepted.ResourceID})
		return traffic.WithHTTPGuard(ctx, &traffic.HTTPGuard{Context: context.Background()}), nil
	}
	in := CampaignAction{CampaignID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", RequestKey: "guarded-frozen-start"}
	receipt, err := service.SubmitBoundCampaignStart(context.Background(), in, guard)
	if err != nil {
		t.Fatal(err)
	}
	if done := awaitGRPCOperation(t, service, receipt.ID); done.Status != "COMPLETED" || done.RunID != receipt.RunID || done.ResourceID != in.CampaignID {
		t.Fatal("exact run receipt was lost", done)
	}
	for range 3 {
		retry, err := service.SubmitBoundCampaignStart(context.Background(), in, guard)
		if err != nil || retry.ID != receipt.ID || retry.RunID != receipt.RunID {
			t.Fatal(retry, err)
		}
	}
	if prepared.Load() != 1 || started.Load() != 1 {
		t.Fatal("bound start repeated its ownership or engine effect", prepared.Load(), started.Load())
	}
}

func TestFrozenOwnershipRejectionRunsNoCampaignEffect(t *testing.T) {
	for _, start := range []bool{false, true} {
		t.Run(map[bool]string{false: "create", true: "start"}[start], func(t *testing.T) {
			var created, started, prepared atomic.Int32
			store := frozenGuardCampaignStore{create: func(context.Context, model.Campaign) error { created.Add(1); return nil }}
			runner := frozenGuardRunner{start: func(context.Context, *model.Campaign) error { started.Add(1); return nil }}
			service := NewEphemeral(Config{Campaigns: store, Runner: runner})
			t.Cleanup(func() { _ = service.Close(context.Background()) })
			guard := func(ctx context.Context, _ Operation) (context.Context, error) {
				prepared.Add(1)
				return ctx, Fail("PERMISSION_DENIED", "task no longer allows this action", KindForbidden)
			}
			submit := func() (*Operation, error) {
				if start {
					return service.SubmitBoundCampaignStart(context.Background(), CampaignAction{CampaignID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", RequestKey: "reject-start"}, guard)
				}
				return service.SubmitFrozenCampaignCreate(context.Background(), frozenCreateCommand(), guard)
			}
			receipt, err := submit()
			if err != nil {
				t.Fatal(err)
			}
			if done := awaitGRPCOperation(t, service, receipt.ID); done.Status != "FAILED" || done.ErrorCode != "PERMISSION_DENIED" || done.ResourceID == "" {
				t.Fatal("ownership refusal lost planned identity", done)
			}
			if retry, err := submit(); err != nil || retry.ID != receipt.ID {
				t.Fatal(retry, err)
			}
			if prepared.Load() != 1 || created.Load() != 0 || started.Load() != 0 {
				t.Fatal("rejected ownership reached an effect or repeated", prepared.Load(), created.Load(), started.Load())
			}
		})
	}
}
