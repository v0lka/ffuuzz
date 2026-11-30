package engine

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

type receiptFindingWriter struct {
	calls atomic.Int32
	err   error
}

func (s *receiptFindingWriter) CreateWithArtifact(context.Context, model.Finding, model.Artifact) error {
	s.calls.Add(1)
	return s.err
}

func (s *receiptFindingWriter) GetByID(context.Context, string) (*model.Finding, error) {
	return nil, nil
}

// An accepted finding owns capacity even before serialization or asynchronous publication.
func TestFindingAdmissionBackpressuresBeforeCompletionQueueOverflow(t *testing.T) {
	q := newCompletionQueue()
	findings := &receiptFindingWriter{}
	metadata := findingPublisher{campaignID: "campaign", findings: findings, completions: q}
	for i := range 256 {
		if err := metadata.createFinding(context.Background(), model.Finding{ID: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	// A cancelled producer cannot insert metadata that has no completion owner.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := metadata.createFinding(cancelled, model.Finding{ID: "cancelled"}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if findings.calls.Load() != 256 {
		t.Fatal("metadata accepted without receipt capacity")
	}
	waiting := make(chan error, 1)
	go func() { waiting <- metadata.createFinding(context.Background(), model.Finding{ID: "next"}) }()
	select {
	case err := <-waiting:
		t.Fatal("full queue did not backpressure admission", err)
	case <-time.After(30 * time.Millisecond):
	}
	// Recovering SQL releases one slot, without repeating filesystem publication.
	var offline atomic.Bool
	offline.Store(true)
	writes := 0
	publisher := &artifactPublisher{campaignID: "campaign", artifacts: capacityArtifactStore{&offline}, completions: q, logger: zerolog.Nop(), artifactWriter: func(context.Context, string, []byte) error { writes++; return nil }}
	if err := publisher.publishArtifact(context.Background(), "0", []byte("evidence")); err == nil {
		t.Fatal("storage outage hidden")
	}
	offline.Store(false)
	if err := q.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-waiting:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("acknowledgement did not resume admission")
	}
	if findings.calls.Load() != 257 || writes != 1 {
		t.Fatal("accepted result lost or target work repeated", findings.calls.Load(), writes)
	}
	// Every remaining accepted finding can publish FAILED even at full queue capacity.
	for i := 1; i < 256; i++ {
		publisher.failArtifact(fmt.Sprint(i))
	}
	publisher.failArtifact("next")
	if len(q.pending) != 0 || q.ordinary != 0 {
		t.Fatal("receipt reservation leaked")
	}
}

func TestRejectedFindingReleasesCompletionReservation(t *testing.T) {
	for _, cause := range []error{model.ErrDuplicateFinding, errors.New("insert failed")} {
		q := newCompletionQueue()
		metadata := findingPublisher{campaignID: "campaign", findings: &receiptFindingWriter{err: cause}, completions: q}
		if err := metadata.createFinding(context.Background(), model.Finding{ID: "rejected"}); !errors.Is(err, cause) {
			t.Fatal(err)
		}
		if len(q.pending) != 0 || q.ordinary != 0 {
			t.Fatal("rejected metadata retained capacity")
		}
	}
}

// A cancelled evidence window must not discard FAILED during a temporary database outage.
func TestFailedArtifactReceiptSurvivesStorageOutage(t *testing.T) {
	store := &publicationAckStore{offline: true}
	q := newCompletionQueue()
	metadata := findingPublisher{campaignID: "campaign", findings: &receiptFindingWriter{}, completions: q}
	if err := metadata.createFinding(context.Background(), model.Finding{ID: "failed"}); err != nil {
		t.Fatal(err)
	}
	writes := 0
	publisher := &artifactPublisher{campaignID: "campaign", artifacts: store, completions: q, logger: zerolog.Nop(), artifactWriter: func(context.Context, string, []byte) error { writes++; return nil }}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := publisher.publishArtifact(cancelled, "failed", []byte("evidence")); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	store.offline = false
	if err := q.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if writes != 0 || store.saved.State != "FAILED" || store.saved.ErrorCode != "WRITE_FAILED" {
		t.Fatal("failure outcome lost", writes, store.saved)
	}
	for _, state := range store.states {
		if state != "FAILED" {
			t.Fatal("failed artifact promoted to READY")
		}
	}
}

func TestCompletionDrainWaitsForUnpublishedReservationsAndHonorsCancellation(t *testing.T) {
	q := newCompletionQueue()
	if err := q.Reserve(context.Background(), "artifact:pending"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := q.Drain(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("unsettled reservation was discarded", err)
	}
	q.ReleaseReservation("artifact:pending")
	if err := q.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// Reproduction has one runtime owner and must not compete with artifact receipt capacity.
func TestReproductionCompletionSurvivesArtifactSaturation(t *testing.T) {
	q := newCompletionQueue()
	for i := range 256 {
		if err := q.Reserve(context.Background(), fmt.Sprint(i)); err != nil {
			t.Fatal(err)
		}
	}
	offline := true
	claims, commits := 0, 0
	store := &mockReproduceFindingStore{
		claimNextReproduceJobFn: func(context.Context) (string, int, bool, error) { claims++; return "finding", 1, true, nil },
		setReproduceStatusFn: func(_ context.Context, _ string, status string) error {
			if status != string(model.ReproduceFailed) {
				t.Error("terminal outcome changed", status)
			}
			if offline {
				return errors.New("database offline")
			}
			commits++
			return nil
		},
	}
	worker := NewReproduceWorker(store, &mockReproduceArtifactStore{}, t.TempDir(), zerolog.Nop())
	worker.completions = q
	worker.poll(context.Background())
	// The accepted result remains owned and blocks another claim during the outage.
	worker.poll(context.Background())
	if claims != 1 || commits != 0 {
		t.Fatal("reproduction accepted duplicate work", claims, commits)
	}
	offline = false
	if err := q.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	if claims != 1 || commits != 1 {
		t.Fatal("reproduction receipt lost or work repeated", claims, commits)
	}
	for i := range 256 {
		q.ReleaseReservation(fmt.Sprint(i))
	}
	if err := q.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
}
