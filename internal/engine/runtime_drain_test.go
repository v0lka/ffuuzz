package engine

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"ffuuzz/internal/app"
	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

type runtimeCampaignDrainStore struct {
	*runHistoryFixture
	finalizing, allowWrite chan struct{}
	closed                 atomic.Bool
	attempts               atomic.Int32
}

func (s *runtimeCampaignDrainStore) Close() error { s.closed.Store(true); return nil }

func (s *runtimeCampaignDrainStore) CompleteRun(ctx context.Context, id string, status model.CampaignStatus, stats model.ExecutionStats, reason string) error {
	attempt := s.attempts.Add(1)
	if attempt == 1 {
		close(s.finalizing)
		<-s.allowWrite
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.closed.Load() {
		return errors.New("SQL pool closed")
	}
	// Make the three inline writes fail so shutdown must also drain the queue.
	if attempt <= 3 {
		return errors.New("temporary write failure")
	}
	return s.runHistoryFixture.CompleteRun(ctx, id, status, stats, reason)
}

func TestRuntimeKeepsSQLForCampaignCompletionQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := model.Campaign{
			ID: "campaign", Status: model.CampaignCreated, RecordingIDs: []string{"seed"},
			Config: model.CampaignConfig{
				Target: model.TargetURL{BaseURL: "http://target.test"},
				Limits: model.CampaignLimits{Workers: 1, MaxTests: 1, ReqTimeoutMs: 1000},
			},
		}
		store := &runtimeCampaignDrainStore{
			runHistoryFixture: &runHistoryFixture{mockCampaignStore: &mockCampaignStore{}, campaign: c},
			finalizing:        make(chan struct{}), allowWrite: make(chan struct{}),
		}
		release := sync.OnceFunc(func() { close(store.allowWrite) })
		defer release()
		client := &http.Client{Transport: adaptiveTransport(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusNoContent, Header: http.Header{}, Body: http.NoBody}, nil
		})}
		e := NewEngine(store, &mockFindingStore{}, &mockArtifactStore{}, corpus.NewManager(resourceRecordings{}, zerolog.Nop()), t.TempDir(), zerolog.Nop(), WithReplayClient(client))
		if err := e.StartCampaign(context.Background(), &c); err != nil {
			t.Fatal(err)
		}
		<-store.finalizing
		cleanup, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
		defer cancel()
		stopped := make(chan error, 1)
		go func() { stopped <- app.Cleanup(cleanup, app.Components{Engine: e, Database: store}) }()
		<-cleanup.Done()
		synctest.Wait()
		if store.closed.Load() {
			t.Fatal("SQL closed before the campaign could finish writing")
		}
		release()
		if err := <-stopped; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("shared timeout was not reported", err)
		}
		synctest.Wait()
		saved, err := store.GetByID(context.Background(), c.ID)
		if err != nil || saved.Status != model.CampaignFinished || store.attempts.Load() <= 3 || !store.closed.Load() {
			t.Fatalf("queued completion did not precede SQL close: campaign=%+v attempts=%d closed=%v error=%v", saved, store.attempts.Load(), store.closed.Load(), err)
		}
	})
}
