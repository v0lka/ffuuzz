package operations

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/model"
)

type reservedRunControls struct {
	mu  sync.Mutex
	row model.RunControl
}

type pendingRunStopReader struct {
	*reservedRunControls
	pending func(context.Context) ([]model.RunControl, error)
}

func (s pendingRunStopReader) Pending(ctx context.Context) ([]model.RunControl, error) {
	return s.pending(ctx)
}

// Read failures remain identifiable and do not prevent delivery after recovery.
func TestRunStopReadFailureIdentifiesPhaseAndPreservesReconciliation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		cause := errors.New("storage read failed")
		reads, failures, delivered := 0, 0, 0
		row := model.RunControl{ID: uuid.NewString(), RunID: uuid.NewString(), Requested: true}
		reader := pendingRunStopReader{pending: func(read context.Context) ([]model.RunControl, error) {
			if _, bounded := read.Deadline(); !bounded {
				t.Fatal("reconciliation read lost its deadline")
			}
			reads++
			if reads <= 2 {
				return nil, cause
			}
			return []model.RunControl{row}, nil
		}}
		c := &coordinator{runControls: reader, onBackgroundError: func(err error) {
			failures++
			if !errors.Is(err, cause) || !strings.Contains(err.Error(), "read pending run stops") {
				t.Fatal("background diagnostic lost its phase or cause", err)
			}
		}, cancelRun: func(got model.RunControl) {
			delivered++
			if got.RunID != row.RunID {
				t.Fatal("recovery changed cancellation identity")
			}
			cancel()
		}}
		c.reconcileRunStops(ctx)
		if reads != 3 || failures != 2 || delivered != 1 {
			t.Fatal("read failures changed reconciliation", reads, failures, delivered)
		}
	})
}

func (s *reservedRunControls) Request(_ context.Context, kind, resource, run string) (*model.RunControl, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if kind != s.row.Kind || resource != s.row.ResourceID || run != s.row.RunID {
		return nil, nil
	}
	s.row.Requested = !s.row.Closed || s.row.Requested
	row := s.row
	return &row, nil
}
func (s *reservedRunControls) Get(_ context.Context, id string) (*model.RunControl, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id != s.row.ID {
		return nil, nil
	}
	row := s.row
	return &row, nil
}
func (s *reservedRunControls) ForRun(_ context.Context, kind, resource, run string) (*model.RunControl, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.row.Kind != kind || s.row.ResourceID != resource || s.row.RunID != run {
		return nil, nil
	}
	row := s.row
	return &row, nil
}
func (s *reservedRunControls) Pending(context.Context) ([]model.RunControl, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.row.Requested && !s.row.Closed {
		return []model.RunControl{s.row}, nil
	}
	return nil, nil
}

// A committed intent survives a lost immediate notification; reconciliation only cancels that run.
func TestReservedStopReconcilesAndDoesNotRetarget(t *testing.T) {
	const campaign = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	const run = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	controls := &reservedRunControls{row: model.RunControl{ID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", Kind: "http", ResourceID: campaign, RunID: run, CreatedAt: time.Now().UTC()}}
	notified := make(chan model.RunControl, 8)
	s := NewEphemeral(Config{RunControls: controls, CancelRun: func(r model.RunControl) {
		select {
		case notified <- r:
		default:
		}
	}})
	defer func() { _ = s.Close(context.Background()) }()
	// Simulate a database commit whose response never reached the submitting request.
	if _, err := controls.Request(context.Background(), "http", campaign, run); err != nil {
		t.Fatal(err)
	}
	select {
	case r := <-notified:
		if r.RunID != run {
			t.Fatal(r)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("lost stop notification")
	}
	in := CampaignAction{CampaignID: campaign, RunID: run, RequestKey: "cancel-this-run"}
	receipt, err := s.SubmitCampaignStop(context.Background(), in)
	if err != nil || receipt.ID != controls.row.ID || receipt.Status != "COMPLETED" {
		t.Fatal(receipt, err)
	}
	if _, err := s.SubmitCampaignStop(context.Background(), CampaignAction{CampaignID: campaign, RequestKey: "missing-run"}); PublicError(err).Code != "RUN_ID_REQUIRED" {
		t.Fatal(err)
	}
	controls.mu.Lock()
	controls.row.Closed = true
	controls.mu.Unlock()
	// Terminal retries remain bound to the old run even when the current campaign changes.
	again, err := s.SubmitCampaignStop(context.Background(), in)
	if err != nil || again.ID != receipt.ID {
		t.Fatal(again, err)
	}
	saved, err := s.Operation(context.Background(), receipt.ID)
	if err != nil || saved.ID != receipt.ID {
		t.Fatal(saved, err)
	}
}

// The receipt and its reservation share an identity even before preparation is entered.
type reservingCampaignLedger struct {
	*gatedCampaignLedger
	controls *reservedRunControls
}

func (l *reservingCampaignLedger) PersistentOperations() {}
func (l *reservingCampaignLedger) Claim(ctx context.Context, in Operation) (*Operation, bool, error) {
	o, created, err := l.MemoryLedger.Claim(ctx, in)
	if err == nil && created && in.RunID != "" {
		l.controls.mu.Lock()
		l.controls.row = model.RunControl{ID: uuid.NewString(), RunID: in.RunID, Kind: "http", ResourceID: in.ResourceID, CreatedAt: in.CreatedAt}
		l.controls.mu.Unlock()
	}
	return o, created, err
}

func TestReservedStopCancelsAcceptedStartBeforeRunExists(t *testing.T) {
	controls := &reservedRunControls{}
	ledger := &reservingCampaignLedger{gatedCampaignLedger: &gatedCampaignLedger{MemoryLedger: NewMemoryLedger(), entered: make(chan struct{})}, controls: controls}
	runner := &blockingCampaignRunner{entered: make(chan struct{})}
	s, err := New(Config{Ledger: ledger, RunControls: controls, CancelRun: func(model.RunControl) {}, Campaigns: actionCampaignStore{}, Runner: runner})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	const campaign = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	start, err := s.SubmitCampaignStart(context.Background(), CampaignAction{CampaignID: campaign, RequestKey: "reserved-queued-start"})
	if err != nil || start.RunID == "" || start.RunID != start.ID {
		t.Fatal(start, err)
	}
	select {
	case <-ledger.entered:
	case <-time.After(2 * time.Second):
		t.Fatal("start did not reach ledger gate")
	}
	stop, err := s.SubmitCampaignStop(context.Background(), CampaignAction{CampaignID: campaign, RunID: start.RunID, RequestKey: "reserved-queued-stop"})
	if err != nil || stop.RunID != start.RunID || stop.ID == start.ID {
		t.Fatal(stop, err)
	}
	if done := awaitGRPCOperation(t, s, start.ID); done.Status != "FAILED" || done.ErrorCode != "CANCELED" {
		t.Fatal(done)
	}
	if got, err := s.Operation(context.Background(), stop.ID); err != nil || got.Kind != "stop_campaign" || got.Status != "COMPLETED" {
		t.Fatal(got, err)
	}
	if runner.starts.Load() != 0 {
		t.Fatal("canceled preparation entered runner")
	}
	// A closed old reservation must not cancel an unrelated later operation.
	controls.mu.Lock()
	controls.row.Closed = true
	controls.mu.Unlock()
	again, err := s.SubmitCampaignStop(context.Background(), CampaignAction{CampaignID: campaign, RunID: start.RunID, RequestKey: "retry-old-stop"})
	if err != nil || again.ID != stop.ID {
		t.Fatal(again, err)
	}
}

func TestProductionConstructorRequiresCompleteCancellation(t *testing.T) {
	ledger := &reservingCampaignLedger{gatedCampaignLedger: &gatedCampaignLedger{MemoryLedger: NewMemoryLedger()}, controls: &reservedRunControls{}}
	for _, cfg := range []Config{
		{Ledger: ledger, RunControls: &reservedRunControls{}},
		{Ledger: ledger, CancelRun: func(model.RunControl) {}},
	} {
		if s, err := New(cfg); err == nil {
			_ = s.Close(context.Background())
			t.Fatal("incomplete cancellation was accepted")
		}
	}
}

func TestReservedStopBeforeDispatchPreventsEffect(t *testing.T) {
	controls := &reservedRunControls{}
	ledger := &reservingCampaignLedger{gatedCampaignLedger: &gatedCampaignLedger{MemoryLedger: NewMemoryLedger()}, controls: controls}
	s, err := New(Config{Ledger: ledger, RunControls: controls, CancelRun: func(model.RunControl) {}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	spec, err := newOperation("stop-before-dispatch", "start_campaign", CampaignAction{CampaignID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"})
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = ledger.Claim(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.SubmitCampaignStop(context.Background(), CampaignAction{CampaignID: spec.ResourceID, RunID: spec.RunID, RequestKey: "stop-before-worker"}); err != nil {
		t.Fatal(err)
	}
	// Retry the accepted command through its public entry point after stop committed.
	if _, err = s.Submit(context.Background(), "stop-before-dispatch", "start_campaign", CampaignAction{CampaignID: spec.ResourceID}, func(context.Context) (string, error) {
		t.Error("canceled effect executed")
		return "", errors.New("unexpected effect")
	}); err != nil {
		t.Fatal(err)
	}
	if done := awaitGRPCOperation(t, s, spec.ID); done.ErrorCode != "CANCELED" {
		t.Fatal(done)
	}
}
