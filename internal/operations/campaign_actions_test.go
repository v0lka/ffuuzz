package operations

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// Accepted preparation belongs to the service, including concurrent retries.
func TestCampaignReceiptSurvivesCallerCancellationAndDuplicateSubmissions(t *testing.T) {
	f := &interruptibleCampaign{status: "CREATED", entered: make(chan struct{})}
	s := NewEphemeral(Config{Campaigns: f, Runner: f})
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	in := CampaignAction{CampaignID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", RequestKey: "shared-start"}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	receipt, err := s.SubmitCampaignStart(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	select {
	case <-f.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("accepted preparation followed the canceled caller")
	}

	// All retries reuse the receipt while its original preparation is blocked.
	var wg sync.WaitGroup
	for range 12 {
		wg.Go(func() {
			retry, err := s.SubmitCampaignStart(context.Background(), in)
			if err != nil || retry.ID != receipt.ID {
				t.Errorf("duplicate acceptance: %+v, %v", retry, err)
			}
		})
	}
	wg.Wait()
	active, err := s.Operation(context.Background(), receipt.ID)
	if err != nil || active.Status != "RUNNING" {
		t.Fatalf("caller canceled accepted work: %+v, %v", active, err)
	}
	// Fill the ordinary pool; explicit stop must retain its reserved capacity.
	for i := range 7 {
		if _, err := s.Submit(context.Background(), fmt.Sprint("occupied-", i), "test", nil, func(ctx context.Context) (string, error) {
			<-ctx.Done()
			return "", ctx.Err()
		}); err != nil {
			t.Fatal(err)
		}
	}
	stop, err := s.SubmitCampaignStop(context.Background(), CampaignAction{CampaignID: in.CampaignID, RequestKey: "explicit-stop"})
	if err != nil {
		t.Fatal(err)
	}
	if done := awaitGRPCOperation(t, s, stop.ID); done.Status != "COMPLETED" {
		t.Fatalf("explicit stop failed: %+v", done)
	}
	if done := awaitGRPCOperation(t, s, receipt.ID); done.Status != "FAILED" || done.ErrorCode != "CANCELED" {
		t.Fatalf("preparation was not canceled by stop: %+v", done)
	}
	if _, err := s.SubmitCampaignStop(context.Background(), in); PublicError(err).Code != "IDEMPOTENCY_CONFLICT" {
		t.Fatal("another action reused the start key", err)
	}
}

// Hold the ledger transition before the runner is entered to expose queued starts.
type gatedCampaignLedger struct {
	*MemoryLedger
	entered chan struct{}
	once    sync.Once
}

// A disconnect during the receipt commit cannot strand accepted work in QUEUED.
type committingCampaignLedger struct {
	*MemoryLedger
	entered chan struct{}
	release chan struct{}
}

func (l *committingCampaignLedger) Claim(ctx context.Context, o Operation) (*Operation, bool, error) {
	close(l.entered)
	select {
	case <-l.release:
		return l.MemoryLedger.Claim(ctx, o)
	case <-ctx.Done():
		return nil, false, ctx.Err()
	}
}

func TestCampaignAcceptanceFinishesCommitAfterCallerDisconnect(t *testing.T) {
	ledger := &committingCampaignLedger{MemoryLedger: NewMemoryLedger(), entered: make(chan struct{}), release: make(chan struct{})}
	s := NewEphemeral(Config{Ledger: ledger})
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type result struct {
		receipt *Operation
		err     error
	}
	submitted := make(chan result, 1)
	go func() {
		o, err := s.SubmitCampaignStart(ctx, CampaignAction{CampaignID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", RequestKey: "disconnect-during-commit"})
		submitted <- result{o, err}
	}()
	select {
	case <-ledger.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("receipt commit did not begin")
	}
	cancel()
	close(ledger.release)
	select {
	case accepted := <-submitted:
		if accepted.err != nil || accepted.receipt == nil {
			t.Fatalf("disconnect interrupted acceptance: %+v", accepted)
		}
		// No campaign store is configured: execution must finish with UNAVAILABLE.
		if done := awaitGRPCOperation(t, s, accepted.receipt.ID); done.Status != "FAILED" || done.ErrorCode != "UNAVAILABLE" {
			t.Fatalf("committed receipt was left without execution: %+v", done)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("receipt commit did not finish")
	}
}

func (l *gatedCampaignLedger) Update(ctx context.Context, o Operation) error {
	if o.Kind == "start_campaign" && o.Status == "RUNNING" {
		l.once.Do(func() { close(l.entered) })
		<-ctx.Done()
		return ctx.Err()
	}
	return l.MemoryLedger.Update(ctx, o)
}

func TestCampaignStopCancelsAcceptedStartBeforePreparation(t *testing.T) {
	ledger := &gatedCampaignLedger{MemoryLedger: NewMemoryLedger(), entered: make(chan struct{})}
	runner := &blockingCampaignRunner{entered: make(chan struct{})}
	s := NewEphemeral(Config{Ledger: ledger, Campaigns: actionCampaignStore{}, Runner: runner})
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	id := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	start, err := s.SubmitCampaignStart(context.Background(), CampaignAction{CampaignID: id, RequestKey: "queued-start"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-ledger.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("operation did not enter the ledger gate")
	}
	stop, err := s.SubmitCampaignStop(context.Background(), CampaignAction{CampaignID: id, RequestKey: "queued-stop"})
	if err != nil {
		t.Fatal(err)
	}
	if done := awaitGRPCOperation(t, s, stop.ID); done.Status != "COMPLETED" {
		t.Fatalf("stop could not interrupt the queued start: %+v", done)
	}
	if done := awaitGRPCOperation(t, s, start.ID); done.ErrorCode != "CANCELED" || done.Status != "FAILED" {
		t.Fatalf("queued start lost cancellation: %+v", done)
	}
	if runner.starts.Load() != 0 {
		t.Fatal("stopped preparation reached the runner")
	}
}

// Previously saved MCP receipts retain their exact argument fingerprint.
func TestCampaignActionReusesLegacyMCPReceiptAfterRestart(t *testing.T) {
	for _, kind := range []string{"start_campaign", "stop_campaign"} {
		t.Run(kind, func(t *testing.T) {
			in := CampaignAction{CampaignID: "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA", RequestKey: kind}
			legacy := struct {
				CampaignID string `json:"campaign_id"`
				RequestKey string `json:"request_key"`
			}{in.CampaignID, in.RequestKey}
			o, err := newOperation(in.RequestKey, kind, legacy)
			if err != nil {
				t.Fatal(err)
			}
			o.Status, o.ResourceID = "COMPLETED", strings.ToLower(in.CampaignID)
			ledger := NewMemoryLedger()
			if _, _, err := ledger.Claim(context.Background(), o); err != nil {
				t.Fatal(err)
			}
			// No resource stores or runner are needed to retrieve a previous command.
			s := NewEphemeral(Config{Ledger: ledger})
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			submit := s.SubmitCampaignStart
			if kind == "stop_campaign" {
				submit = s.SubmitCampaignStop
			}
			retry, err := submit(context.Background(), in)
			if err != nil || retry.ID != o.ID || retry.Status != o.Status || retry.ResourceID != o.ResourceID {
				t.Fatalf("legacy receipt was not reused: %+v, %v", retry, err)
			}
		})
	}
}
