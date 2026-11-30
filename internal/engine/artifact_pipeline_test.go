package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

func TestArtifactPipelineDrainsFIFOIncludingRewrites(t *testing.T) {
	var got []string
	p := newArtifactPipeline(model.DefaultArtifactPipelineConfig(), func(_ context.Context, id string, data []byte) error {
		got = append(got, id+":"+string(data))
		return nil
	}, nil, nil)
	for i := range 1000 {
		if err := p.Submit(context.Background(), "same-finding", []byte(fmt.Sprint(i))); err != nil {
			t.Fatal(err)
		}
	}
	p.CloseAndWait()
	p.CloseAndWait()
	for i := range 1000 {
		if got[i] != fmt.Sprintf("same-finding:%d", i) {
			t.Fatal("rewrite reordered", i)
		}
	}
	s := p.Stats()
	if !s.Closed || s.Accepted != 1000 || s.Published != 1000 || s.Failed != 0 || s.Pending != 0 || s.PendingBytes != 0 || s.PeakPending > 16 {
		t.Fatal(s)
	}
	if err := p.Submit(context.Background(), "late", []byte("x")); !errors.Is(err, errArtifactPipelineClosed) {
		t.Fatal(err)
	}
}

func TestArtifactPipelineBudgetsIncludeInflightAndSupportCancellation(t *testing.T) {
	for _, mode := range []string{"files", "bytes"} {
		t.Run(mode, func(t *testing.T) {
			cfg := model.DefaultArtifactPipelineConfig()
			cfg.Files = 1
			first, second := []byte("first"), []byte("second")
			if mode == "bytes" {
				cfg.Files = 4
				first = make([]byte, 9<<20)
				second = make([]byte, 8<<20)
			}
			entered, release := make(chan struct{}), make(chan struct{})
			p := newArtifactPipeline(cfg, func(context.Context, string, []byte) error {
				select {
				case <-entered:
				default:
					close(entered)
					<-release
				}
				return nil
			}, nil, nil)
			if err := p.Submit(context.Background(), "first", first); err != nil {
				t.Fatal(err)
			}
			<-entered
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
			defer cancel()
			if err := p.Submit(ctx, "second", second); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal(err)
			}
			if s := p.Stats(); s.Accepted != 1 || s.Pending != 1 || s.PeakPendingBytes > cfg.Bytes || s.Waits != 1 || s.Rejected != 1 {
				t.Fatal(s)
			}
			close(release)
			p.CloseAndWait()
			if p.Stats().Published != 1 {
				t.Fatal("lost accepted evidence")
			}
		})
	}
}

func TestArtifactPipelineCloseWakesBlockedProducersAndWaitsForWriter(t *testing.T) {
	cfg := model.DefaultArtifactPipelineConfig()
	cfg.Files = 1
	entered, release := make(chan struct{}), make(chan struct{})
	p := newArtifactPipeline(cfg, func(context.Context, string, []byte) error { close(entered); <-release; return nil }, nil, nil)
	if err := p.Submit(context.Background(), "first", []byte("first")); err != nil {
		t.Fatal(err)
	}
	<-entered
	result := make(chan error, 1)
	go func() { result <- p.Submit(context.Background(), "second", []byte("second")) }()
	done := make(chan struct{})
	go func() { p.CloseAndWait(); close(done) }()
	select {
	case err := <-result:
		if !errors.Is(err, errArtifactPipelineClosed) {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("producer stuck after close")
	}
	select {
	case <-done:
		t.Fatal("close returned with active writer")
	default:
	}
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("drain stuck")
	}
}

func TestArtifactPipelineAcceptedCancellationAndExpiredQueueWindow(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var errorsSeen []error
	p := newArtifactPipeline(model.DefaultArtifactPipelineConfig(), func(ctx context.Context, id string, _ []byte) error {
		if id == "first" {
			close(entered)
			<-release
			return ctx.Err()
		}
		return ctx.Err()
	}, func(err error) { errorsSeen = append(errorsSeen, err) }, nil)
	ctx, cancel := context.WithCancel(context.Background())
	if err := p.Submit(ctx, "first", []byte("x")); err != nil {
		t.Fatal(err)
	}
	<-entered
	cancel() // accepted work is detached from producer cancellation
	deadline, done := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer done()
	if err := p.Submit(deadline, "expired", []byte("x")); err != nil {
		t.Fatal(err)
	}
	<-deadline.Done()
	close(release)
	p.CloseAndWait()
	if s := p.Stats(); s.Published != 1 || s.Failed != 1 || len(errorsSeen) != 1 || !errors.Is(errorsSeen[0], context.DeadlineExceeded) {
		t.Fatal(s, errorsSeen)
	}
}

func TestQueuedArtifactFreezesPayloadBeforeSessionChanges(t *testing.T) {
	gate := make(chan struct{})
	var payload model.ArtifactPayload
	publisher := &artifactPublisher{campaignID: "campaign", artifacts: &mockArtifactStore{}, logger: zerolog.Nop(), artifactWriter: func(_ context.Context, _ string, data []byte) error {
		<-gate
		return json.Unmarshal(data, &payload)
	}}
	p := newArtifactPipeline(model.DefaultArtifactPipelineConfig(), publisher.publishArtifact, nil, nil)
	w := NewWorker(WorkerConfig{CampaignID: "campaign", Artifacts: &mockArtifactStore{}, publication: p, Logger: zerolog.Nop()})
	session := model.RecordingSession{ID: "recording", Entries: []model.Exchange{{Request: model.RequestData{Method: "POST", Path: "/original", Headers: map[string][]string{"X-Key": {"before"}}}}}}
	control := session
	control.Entries = []model.Exchange{model.CloneExchange(session.Entries[0])}
	ops := []string{"header:remove"}
	hit := anomaly.AnomalyHit{Type: model.FindingServerError, ControlSession: &control, HitExchangeIndex: 0}
	if err := w.evidenceForTest().writeArtifact(context.Background(), "finding", session, hit, 42, ops); err != nil {
		t.Fatal(err)
	}
	session.Entries[0].Request.Headers["X-Key"][0] = "after"
	control.Entries[0].Request.Path = "/after"
	ops[0] = "after"
	close(gate)
	p.CloseAndWait()
	if payload.Session.Entries[0].Request.Headers["X-Key"][0] != "before" || payload.ServerErrorControlSession.Entries[0].Request.Path != "/original" || !reflect.DeepEqual(payload.MutationOps, []string{"header:remove"}) {
		t.Fatal("queued data aliased later mutation")
	}
}

type pipelineReceiptStore struct {
	mockArtifactStore
	mu     sync.Mutex
	states []string
}

func (s *pipelineReceiptStore) SetPublication(_ context.Context, a model.Artifact) error {
	state := a.State
	s.mu.Lock()
	defer s.mu.Unlock()
	s.states = append(s.states, state)
	return nil
}

func TestArtifactPipelineWriteFailureMarksReceiptAndRejectsOversize(t *testing.T) {
	s := &pipelineReceiptStore{}
	w := NewWorker(WorkerConfig{CampaignID: "campaign", Artifacts: s, Logger: zerolog.Nop(), ArtifactWriter: func(context.Context, string, []byte) error { return model.ErrStorageLimit }})
	failures := 0
	p := newArtifactPipeline(model.DefaultArtifactPipelineConfig(), w.evidenceForTest().publisher.publishArtifact, func(error) { failures++ }, nil)
	w.evidenceForTest().publication = p
	if err := w.evidenceForTest().writeArtifact(context.Background(), "finding", model.RecordingSession{}, anomaly.AnomalyHit{}, 1, nil); err != nil {
		t.Fatal("should return after admission", err)
	}
	p.CloseAndWait()
	if failures != 1 || p.Stats().Failed != 1 || !reflect.DeepEqual(s.states, []string{"FAILED"}) {
		t.Fatal(failures, p.Stats(), s.states)
	}
	oversize := model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{BodyB64: strings.Repeat("A", 16<<20)}}}}
	if err := w.evidenceForTest().writeArtifact(context.Background(), "oversize", oversize, anomaly.AnomalyHit{}, 1, nil); err == nil {
		t.Fatal("oversize artifact accepted")
	}
	if p.Stats().Accepted != 1 || !reflect.DeepEqual(s.states, []string{"FAILED", "FAILED"}) {
		t.Fatal(p.Stats(), s.states)
	}
}

func TestArtifactPipelineExpiredWriteCannotPublishReady(t *testing.T) {
	s := &pipelineReceiptStore{}
	entered := make(chan struct{})
	w := NewWorker(WorkerConfig{CampaignID: "campaign", Artifacts: s, Logger: zerolog.Nop(), ArtifactWriter: func(ctx context.Context, _ string, _ []byte) error {
		close(entered)
		<-ctx.Done()
		return nil // A noninterruptible writer can finish after its deadline.
	}})
	p := newArtifactPipeline(model.DefaultArtifactPipelineConfig(), w.evidenceForTest().publisher.publishArtifact, nil, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	if err := p.Submit(ctx, "finding", []byte("{}")); err != nil {
		t.Fatal(err)
	}
	<-entered
	p.CloseAndWait()
	if p.Stats().Failed != 1 || p.Stats().Published != 0 || !reflect.DeepEqual(s.states, []string{"FAILED"}) {
		t.Fatal("expired write marked ready", p.Stats(), s.states)
	}
}

func TestArtifactPipelineMultipleProducersDoNotLoseEvidence(t *testing.T) {
	seen := map[string]bool{}
	p := newArtifactPipeline(model.DefaultArtifactPipelineConfig(), func(_ context.Context, id string, _ []byte) error {
		if seen[id] {
			t.Error("duplicate")
		}
		seen[id] = true
		return nil
	}, nil, nil)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			for i := range 100 {
				if err := p.Submit(ctx, fmt.Sprintf("%d:%d", worker, i), []byte("data")); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	wg.Wait()
	p.CloseAndWait()
	if len(seen) != 800 || p.Stats().Accepted != 800 || p.Stats().Published != 800 {
		t.Fatal(len(seen), p.Stats())
	}
	tracker := &executionTracker{}
	tracker.setArtifactPipeline(p)
	tracker.freezeArtifactPipeline()
	if tracker.artifactSnapshot != nil || !tracker.snapshot().Artifacts.Closed {
		t.Fatal("closed queue retained in registry")
	}
}
