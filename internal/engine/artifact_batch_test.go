package engine

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

func TestArtifactPipelineCoalescesBoundedGroupsWithoutCombiningRewrites(t *testing.T) {
	cfg := model.DefaultArtifactPipelineConfig()
	cfg.Files = 64
	entered, release := make(chan struct{}), make(chan struct{})
	var got []string
	calls, largest := 0, 0
	batch := func(jobs []artifactJob) []error {
		calls++
		largest = max(largest, len(jobs))
		if jobs[0].findingID == "gate" {
			close(entered)
			<-release
		}
		seen := map[string]bool{}
		for _, job := range jobs {
			if seen[job.findingID] {
				t.Error("versions of the same finding grouped before receipts")
			}
			seen[job.findingID] = true
			got = append(got, job.findingID+":"+string(job.data))
		}
		return make([]error, len(jobs))
	}
	p := newArtifactPipeline(cfg, nil, nil, batch)
	if err := p.Submit(context.Background(), "gate", []byte("0")); err != nil {
		t.Fatal(err)
	}
	<-entered
	want := []string{"gate:0"}
	for i := range 40 {
		id := fmt.Sprint(i)
		if i == 5 || i == 6 {
			id = "rewrite"
		}
		data := fmt.Sprint(i)
		want = append(want, id+":"+data)
		if err := p.Submit(context.Background(), id, []byte(data)); err != nil {
			t.Fatal(err)
		}
	}
	close(release)
	p.CloseAndWait()
	s := p.Stats()
	if !reflect.DeepEqual(got, want) || largest != artifactio.MaxBatchFiles || s.PeakBatch != largest || s.Batches != int64(calls) || s.Accepted != 41 || s.Published != 41 || s.PendingBytes != 0 || !s.Closed {
		t.Fatal(got, want, s, calls)
	}
}

func TestArtifactBatchIssuesNoReadyUntilWriterCompletes(t *testing.T) {
	s := &pipelineReceiptStore{}
	w := NewWorker(WorkerConfig{CampaignID: "campaign", Artifacts: s, Logger: zerolog.Nop()})
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan []error, 1)
	go func() {
		done <- w.evidenceForTest().publisher.publishArtifactBatch([]artifactJob{{"first", []byte("one"), time.Now().Add(time.Second)}, {"second", []byte("two"), time.Now().Add(time.Second)}}, func(items []artifactio.Publication) []error {
			close(entered)
			<-release
			return make([]error, len(items))
		})
	}()
	<-entered
	s.mu.Lock()
	n := len(s.states)
	s.mu.Unlock()
	if n != 0 {
		t.Error("READY issued before filesystem commit")
	}
	close(release)
	for _, err := range <-done {
		if err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(s.states, []string{"READY", "READY"}) {
		t.Fatal(s.states)
	}
}

func TestArtifactBatchKeepsIndividualDeadlinesAndErrors(t *testing.T) {
	for _, mode := range []string{"partial", "expired", "invalid-result"} {
		t.Run(mode, func(t *testing.T) {
			s := &pipelineReceiptStore{}
			w := NewWorker(WorkerConfig{CampaignID: "campaign", Artifacts: s, Logger: zerolog.Nop()})
			deadline := time.Now().Add(time.Second)
			if mode == "expired" {
				deadline = time.Now().Add(-time.Second)
			}
			jobs := []artifactJob{{"first", []byte("one"), deadline}, {"second", []byte("two"), time.Now().Add(time.Second)}}
			results := w.evidenceForTest().publisher.publishArtifactBatch(jobs, func([]artifactio.Publication) []error {
				if mode == "invalid-result" {
					return nil
				}
				if mode == "partial" {
					return []error{nil, model.ErrStorageLimit}
				}
				return []error{nil, nil}
			})
			want := []string{"READY", "FAILED"}
			if mode == "expired" {
				want = []string{"FAILED", "READY"}
				if !errors.Is(results[0], context.DeadlineExceeded) {
					t.Fatal(results)
				}
			}
			if mode == "invalid-result" {
				want = []string{"FAILED", "FAILED"}
			}
			if !reflect.DeepEqual(s.states, want) {
				t.Fatal(s.states, want, results)
			}
		})
	}
}

func TestGroupedArtifactRewritesMatchEachReadyReceipt(t *testing.T) {
	dir := t.TempDir()
	budget, err := artifactio.NewBudget(dir, 1<<20, 10)
	if err != nil {
		t.Fatal(err)
	}
	var versions []string
	store := &mockArtifactStore{createFn: func(ctx context.Context, a model.Artifact) error {
		data, err := artifactio.ReadVerified(ctx, dir, a.FilePath, a.SizeBytes, a.SHA256)
		if err == nil {
			versions = append(versions, string(data))
		}
		return err
	}}
	w := NewWorker(WorkerConfig{CampaignID: "campaign", Artifacts: store, Logger: zerolog.Nop()})
	entered, release := make(chan struct{}), make(chan struct{})
	batch := func(jobs []artifactJob) []error {
		if jobs[0].findingID == "gate" {
			close(entered)
			<-release
		}
		return w.evidenceForTest().publisher.publishArtifactBatch(jobs, budget.WriteBatch)
	}
	p := newArtifactPipeline(model.DefaultArtifactPipelineConfig(), nil, nil, batch)
	if err := p.Submit(context.Background(), "gate", []byte("gate")); err != nil {
		t.Fatal(err)
	}
	<-entered
	for _, job := range []artifactJob{{findingID: "finding", data: []byte("original")}, {findingID: "finding", data: []byte("minimized")}, {findingID: "another", data: []byte("other")}} {
		if err := p.Submit(context.Background(), job.findingID, job.data); err != nil {
			t.Fatal(err)
		}
	}
	close(release)
	p.CloseAndWait()
	if s := p.Stats(); s.Failed != 0 || s.Published != 4 || !reflect.DeepEqual(versions, []string{"gate", "original", "minimized", "other"}) {
		t.Fatal("READY described a different file version", s, versions)
	}
}
