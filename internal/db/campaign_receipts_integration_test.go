package db

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

// Only the receipt uses SQL; the runner records effects without sending traffic.
type receiptCampaignFixture struct {
	operations.CampaignStore
	starts atomic.Int32
}

func (*receiptCampaignFixture) GetByID(_ context.Context, id string) (*model.Campaign, error) {
	return &model.Campaign{ID: id, Status: model.CampaignCreated, Config: model.CampaignConfig{
		Target: model.TargetURL{BaseURL: "http://example.invalid"},
		Limits: model.CampaignLimits{Workers: 1, RPS: 1, MaxTests: 1, ReqTimeoutMs: 1000},
	}}, nil
}

func (f *receiptCampaignFixture) StartCampaign(context.Context, *model.Campaign) error {
	f.starts.Add(1)
	return nil
}
func (*receiptCampaignFixture) StopCampaign(context.Context, string) error { return nil }
func (*receiptCampaignFixture) IsRunning(string) bool                      { return false }

// A new application service must read the committed command without repeating it.
func TestLiveCampaignCommandReceiptSurvivesNewService(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	f := &receiptCampaignFixture{}
	ledger := NewOperationStore(d.DB)
	s, err := operations.New(operations.Config{Campaigns: f, Runner: f, Ledger: ledger})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	in := operations.CampaignAction{CampaignID: uuid.NewString(), RequestKey: uuid.NewString()}
	receipt, err := s.SubmitCampaignStart(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = s.Close(context.Background())
		_, _ = d.DB.Exec("DELETE FROM operation_requests WHERE id=$1", receipt.ID)
	})
	deadline := time.Now().Add(5 * time.Second)
	var done *operations.Operation
	for time.Now().Before(deadline) {
		done, err = s.Operation(ctx, receipt.ID)
		if err != nil {
			t.Fatal(err)
		}
		if done.State().Terminal() {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if done.Status != "COMPLETED" || done.ResourceID != in.CampaignID || f.starts.Load() != 1 {
		t.Fatalf("receipt was not committed after execution: %+v, starts=%d", done, f.starts.Load())
	}
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}

	// Recovery retains completed receipts and their global idempotency key.
	if err := ledger.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	restarted, err := operations.New(operations.Config{Ledger: NewOperationStore(d.DB)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = restarted.Close(context.Background()) })
	retry, err := restarted.SubmitCampaignStart(ctx, in)
	if err != nil || retry.ID != receipt.ID || retry.Status != "COMPLETED" || retry.ResourceID != in.CampaignID {
		t.Fatalf("new service lost the committed receipt: %+v, %v", retry, err)
	}
	if _, err := restarted.SubmitCampaignStop(ctx, in); operations.PublicError(err).Code != "IDEMPOTENCY_CONFLICT" {
		t.Fatal("new service allowed a different command to reuse the key", err)
	}
}
