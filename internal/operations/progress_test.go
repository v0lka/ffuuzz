package operations

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/model"
)

type progressCampaignStore struct {
	mu  sync.Mutex
	c   model.Campaign
	err error
}

func (s *progressCampaignStore) GetByID(ctx context.Context, id string) (*model.Campaign, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	if id != s.c.ID {
		return nil, nil
	}
	c := s.c
	return &c, nil
}
func (*progressCampaignStore) Create(context.Context, model.Campaign) error { return nil }

func progressService(t *testing.T) (*Service, *progressCampaignStore, ProgressInput) {
	t.Helper()
	store := &progressCampaignStore{c: model.Campaign{ID: uuid.NewString(), Status: model.CampaignRunning, TestsDone: 3}}
	s := NewEphemeral(Config{Campaigns: store})
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	return s, store, ProgressInput{Kind: "campaign", ID: store.c.ID, WaitSeconds: 1}
}

func TestProgressWindowCoalescesAndCanResume(t *testing.T) {
	s, store, in := progressService(t)
	in.WaitSeconds = 2
	var snapshots []ProgressSnapshot
	result, err := s.WatchProgress(context.Background(), in, func(_ context.Context, p ProgressSnapshot) error {
		snapshots = append(snapshots, p)
		return nil
	})
	if err != nil || !result.WindowExpired || result.Snapshot.Terminal || len(snapshots) != 1 {
		t.Fatalf("unchanged window: %+v, %v, snapshots=%v", result, err, snapshots)
	}
	store.mu.Lock()
	store.c.Status, store.c.TestsDone = model.CampaignFinished, 8
	store.mu.Unlock()
	result, err = s.WatchProgress(context.Background(), in, nil)
	if err != nil || result.WindowExpired || !result.Snapshot.Terminal || result.Snapshot.TestsDone != 8 {
		t.Fatalf("resumed snapshot: %+v, %v", result, err)
	}
}

func TestProgressAdmissionCancellationAndShutdown(t *testing.T) {
	s, _, in := progressService(t)
	in.WaitSeconds = 30
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := make(chan struct{}, maxProgressWatchers)
	done := make(chan error, maxProgressWatchers)
	for range maxProgressWatchers {
		go func() {
			_, err := s.WatchProgress(ctx, in, func(context.Context, ProgressSnapshot) error { started <- struct{}{}; return nil })
			done <- err
		}()
	}
	for range maxProgressWatchers {
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("watch did not start")
		}
	}
	if _, err := s.WatchProgress(ctx, in, nil); PublicError(err).Code != "BUSY" {
		t.Fatalf("admission: %v", err)
	}
	cancel()
	for range maxProgressWatchers {
		select {
		case err := <-done:
			if !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("canceled observer retained its slot")
		}
	}

	// Reuse a released slot, then prove shutdown cancels its wait.
	go func() {
		_, err := s.WatchProgress(context.Background(), in, func(context.Context, ProgressSnapshot) error { started <- struct{}{}; return nil })
		done <- err
	}()
	<-started
	closeCtx, closeCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer closeCancel()
	if err := s.Close(closeCtx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; PublicError(err).Code != "UNAVAILABLE" {
		t.Fatal(err)
	}
	if _, err := s.WatchProgress(context.Background(), in, nil); PublicError(err).Code != "UNAVAILABLE" {
		t.Fatal(err)
	}
}

func TestProgressRejectsInvalidInputsAndPrivateStates(t *testing.T) {
	s, store, good := progressService(t)
	for _, in := range []ProgressInput{{Kind: "campaign", ID: "bad"}, {Kind: "other", ID: good.ID}, {Kind: "campaign", ID: good.ID, WaitSeconds: -1}, {Kind: "campaign", ID: good.ID, WaitSeconds: 31}} {
		if _, err := s.WatchProgress(context.Background(), in, nil); err == nil {
			t.Fatalf("accepted %+v", in)
		}
	}
	for _, status := range []model.CampaignStatus{"PRIVATE_ERROR:/secret/path", ""} {
		store.c.Status = status
		if _, err := s.WatchProgress(context.Background(), good, func(context.Context, ProgressSnapshot) error { t.Error("private state emitted"); return nil }); PublicError(err).Code != "INVALID_STATE" {
			t.Fatal(err)
		}
	}
	store.c.Status = model.CampaignFinished
	store.c.TestsDone = -1
	store.c.Execution = model.ExecutionStats{Available: true, RequestsAttempted: -7, RequestsSent: -3}
	result, err := s.WatchProgress(context.Background(), good, nil)
	if err != nil || result.Snapshot.TestsDone != 0 || result.Snapshot.RequestsSent != 0 || result.Snapshot.RequestsAttempted != 0 {
		t.Fatal(result, err)
	}
}

func TestProgressEmitterFailureReleasesSlot(t *testing.T) {
	s, _, in := progressService(t)
	want := errors.New("notification transport closed")
	for range maxProgressWatchers + 1 {
		if _, err := s.WatchProgress(context.Background(), in, func(context.Context, ProgressSnapshot) error { return want }); !errors.Is(err, want) {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.WatchProgress(ctx, in, nil); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestStoppingProgressPreservesAcceptedJobAndRecoveredReceipts(t *testing.T) {
	ledger := NewMemoryLedger()
	s := NewEphemeral(Config{Ledger: ledger})
	defer func() { _ = s.Close(context.Background()) }()
	started, finish, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	jobCtx := make(chan context.Context, 1)
	o, err := s.Submit(context.Background(), "progress-job", "test", nil, func(ctx context.Context) (string, error) {
		jobCtx <- ctx
		select {
		case <-finish:
			close(finished)
			return "resource", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := <-jobCtx
	done := make(chan error, 1)
	go func() {
		_, err := s.WatchProgress(context.Background(), ProgressInput{Kind: "operation", ID: o.ID, WaitSeconds: 30}, func(context.Context, ProgressSnapshot) error { close(started); return nil })
		done <- err
	}()
	<-started
	s.StopProgress()
	select {
	case err := <-done:
		if PublicError(err).Code != "UNAVAILABLE" {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("observer delayed HTTP shutdown")
	}
	if ctx.Err() != nil {
		t.Fatal("stopping progress canceled accepted work", ctx.Err())
	}
	close(finish)
	<-finished
	if _, err := s.WatchProgress(context.Background(), ProgressInput{Kind: "operation", ID: o.ID}, nil); PublicError(err).Code != "UNAVAILABLE" {
		t.Fatal(err)
	}

	// A restarted observer reads retained receipts without resubmitting effects.
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	recovered := NewEphemeral(Config{Ledger: ledger})
	defer func() { _ = recovered.Close(context.Background()) }()
	result, err := recovered.WatchProgress(context.Background(), ProgressInput{Kind: "operation", ID: o.ID}, nil)
	if err != nil || result.Snapshot.Status != "COMPLETED" || !result.Snapshot.Terminal {
		t.Fatal(result, err)
	}
	interrupted := Operation{ID: uuid.NewString(), Status: "INTERRUPTED", ErrorCode: "PRIVATE_ERROR", Result: []byte(`{"private":"PRIVATE_RESULT"}`)}
	if _, _, err := ledger.Claim(context.Background(), interrupted); err != nil {
		t.Fatal(err)
	}
	result, err = recovered.WatchProgress(context.Background(), ProgressInput{Kind: "operation", ID: interrupted.ID}, nil)
	if err != nil || result.Snapshot.Status != "INTERRUPTED" || !result.Snapshot.Terminal {
		t.Fatal(result, err)
	}
}
