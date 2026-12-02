package engine

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

type blockedStartupReader struct{ entered chan struct{} }

type uncertainStartupStore struct {
	*resourceCampaignStore
	cancel context.CancelFunc
}

func (s uncertainStartupStore) UpdateStatus(ctx context.Context, id string, old, next model.CampaignStatus) (bool, error) {
	ok, err := s.resourceCampaignStore.UpdateStatus(ctx, id, old, next)
	if ok && next == model.CampaignStarting {
		s.cancel()
		return ok, ctx.Err()
	}
	return ok, err
}

func TestStartupCancellationAfterCommitRepairsStatus(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := model.Campaign{ID: "uncertain-start", Status: model.CampaignCreated, RecordingIDs: []string{"seed"}}
	cs := uncertainStartupStore{&resourceCampaignStore{items: map[string]model.Campaign{c.ID: c}}, cancel}
	e := NewEngine(cs, &mockFindingStore{}, &mockArtifactStore{}, nil, t.TempDir(), zerolog.Nop())
	if err := e.StartCampaign(ctx, &c); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	stored, _ := cs.GetByID(context.Background(), c.ID)
	if stored.Status != model.CampaignStopped || e.IsRunning(c.ID) {
		t.Fatal("cancelled startup left STARTING", stored.Status)
	}
}

func (r blockedStartupReader) GetByID(ctx context.Context, _ string, _ bool, _ int) (*model.RecordingSession, error) {
	close(r.entered)
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestShutdownCancelsCorpusStartupAndRejectsNewWork(t *testing.T) {
	c := model.Campaign{ID: "startup", Status: model.CampaignCreated, RecordingIDs: []string{"seed"}}
	cs := &resourceCampaignStore{items: map[string]model.Campaign{c.ID: c}}
	reader := blockedStartupReader{make(chan struct{})}
	mgr := corpus.NewManager(reader, zerolog.Nop())
	e := NewEngine(cs, &mockFindingStore{}, &mockArtifactStore{}, mgr, t.TempDir(), zerolog.Nop())
	result := make(chan error, 1)
	go func() { result <- e.StartCampaign(context.Background(), &c) }()
	select {
	case <-reader.entered:
	case <-time.After(time.Second):
		t.Fatal("startup did not enter corpus")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := e.StopAll(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, context.Canceled) {
		t.Fatalf("startup cancellation: %v", err)
	}
	if e.IsRunning(c.ID) || e.resources.workers != 0 {
		t.Fatal("shutdown returned with live startup or reservation")
	}
	if got, _ := cs.GetByID(ctx, c.ID); got.Status != model.CampaignStopped {
		t.Fatal(got.Status)
	}
	if err := e.StartCampaign(ctx, &c); err == nil {
		t.Fatal("start accepted after shutdown")
	}
}

type blockedGroupingStore struct {
	mockFindingStore
	entered chan struct{}
	release chan struct{}
}

func (s *blockedGroupingStore) ListUngroupedConfirmed(context.Context, string, int) ([]model.Finding, error) {
	close(s.entered)
	<-s.release
	return nil, nil
}

func TestShutdownWaitsForFinalPersistenceAndHonorsDeadline(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) }))
	defer target.Close()
	c := model.Campaign{ID: "drain", Status: model.CampaignCreated, RecordingIDs: []string{"seed"}, Config: model.CampaignConfig{Target: model.TargetURL{BaseURL: target.URL}, Limits: model.CampaignLimits{Workers: 1, MaxTests: 1, ReqTimeoutMs: 1000}}}
	cs := &resourceCampaignStore{items: map[string]model.Campaign{c.ID: c}}
	fs := &blockedGroupingStore{entered: make(chan struct{}), release: make(chan struct{})}
	mgr := corpus.NewManager(resourceRecordings{}, zerolog.Nop())
	e := NewEngine(cs, fs, &mockArtifactStore{}, mgr, t.TempDir(), zerolog.Nop())
	if err := e.StartCampaign(context.Background(), &c); err != nil {
		t.Fatal(err)
	}
	select {
	case <-fs.entered:
	case <-time.After(time.Second):
		t.Fatal("campaign did not reach final persistence")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := e.StopAll(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("shutdown failed to wait for grouping", err)
	}
	close(fs.release)
	ctx2, done := context.WithTimeout(context.Background(), time.Second)
	defer done()
	if err := e.StopAll(ctx2); err != nil {
		t.Fatal(err)
	}
	if e.IsRunning(c.ID) || e.resources.workers != 0 {
		t.Fatal("shutdown returned before release")
	}
}

func TestArtifactWriteFailureFailsCampaignInsteadOfLosingEvidenceSilently(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer target.Close()
	c := model.Campaign{ID: "disk-full", Status: model.CampaignCreated, RecordingIDs: []string{"seed"}, Config: model.CampaignConfig{Target: model.TargetURL{BaseURL: target.URL}, Limits: model.CampaignLimits{Workers: 1, MaxTests: 100, ReqTimeoutMs: 1000}, Anomaly: model.AnomalyConfig{Detect5xx: true}}}
	cs := &resourceCampaignStore{items: map[string]model.Campaign{c.ID: c}}
	mgr := corpus.NewManager(resourceRecordings{}, zerolog.Nop())
	writes := make(chan struct{}, 1)
	e := NewEngine(cs, &mockFindingStore{}, &mockArtifactStore{}, mgr, t.TempDir(), zerolog.Nop(), WithArtifactWriter(func(context.Context, string, []byte) error {
		select {
		case writes <- struct{}{}:
		default:
		}
		return model.ErrStorageLimit
	}))
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	defer func() {
		if err := e.StopAll(ctx); err != nil {
			t.Error(err)
		}
	}()
	if err := e.StartCampaign(ctx, &c); err != nil {
		t.Fatal(err)
	}
	select {
	case <-writes:
	case <-ctx.Done():
		t.Fatal("no finding attempted publication")
	}
	for e.IsRunning(c.ID) {
		select {
		case <-ctx.Done():
			t.Fatal("failed campaign still running")
		case <-time.After(time.Millisecond):
		}
	}
	stored, _ := cs.GetByID(ctx, c.ID)
	if stored.Status != model.CampaignFailed {
		t.Fatal("persistence failure reported as success", stored.Status)
	}
}

func TestReproductionCancellationPersistsFailureBeforeWorkerExits(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	saved := ""
	fs := &mockReproduceFindingStore{
		getByIDFn: func(ctx context.Context, _ string) (*model.Finding, error) { return nil, ctx.Err() },
		setReproduceStatusFn: func(ctx context.Context, _ string, status string) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			saved = status
			return nil
		},
	}
	w := NewReproduceWorker(fs, &mockArtifactStore{}, t.TempDir(), zerolog.Nop())
	w.processJob(ctx, model.ReproductionAttempt{ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", FindingID: "interrupted", Runs: 1})
	if saved != "FAILED" {
		t.Fatal("cancelled replay remained RUNNING", saved)
	}
}
