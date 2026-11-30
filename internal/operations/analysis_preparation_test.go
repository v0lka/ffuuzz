package operations

import (
	"context"
	"ffuuzz/internal/model"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type admissionEvidenceReader struct {
	entered chan struct{}
	release chan struct{}
	reads   atomic.Int32
}

// Shutdown owns preparation too, before any history or provider call is accepted.
func TestAnalysisPreparationParticipatesInShutdown(t *testing.T) {
	service := NewEphemeral(Config{Analyzer: rootCauseAnalyzer(func(*model.FindingEvidence) (*model.LLMAnalysis, error) {
		t.Error("cancelled preparation reached the model")
		return nil, nil
	})})
	reader := &admissionEvidenceReader{entered: make(chan struct{}, 1), release: make(chan struct{})}
	service.AnalysisService.findings = reader
	result := make(chan error, 1)
	go func() {
		_, err := service.AnalyzeFinding(context.Background(), "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb")
		result <- err
	}()
	select {
	case <-reader.entered:
	case <-time.After(time.Second):
		t.Fatal("preparation did not start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := service.Close(ctx); err != nil {
		t.Fatal("preparation did not drain", err)
	}
	if err := <-result; PublicError(err).Code != "CANCELED" {
		t.Fatal("preparation ignored runtime cancellation", err)
	}
}

func (*admissionEvidenceReader) Finding(_ context.Context, id string) (*model.Finding, error) {
	return &model.Finding{ID: id, CampaignID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}, nil
}
func (r *admissionEvidenceReader) findingEvidence(ctx context.Context, _ *model.Finding) (*model.FindingEvidence, error) {
	r.reads.Add(1)
	r.entered <- struct{}{}
	select {
	case <-r.release:
		return &model.FindingEvidence{State: "ready"}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
func TestAnalysisRejectsBeforeEvidenceReadWhenFull(t *testing.T) {
	s := NewEphemeral(Config{Analyzer: rootCauseAnalyzer(func(*model.FindingEvidence) (*model.LLMAnalysis, error) {
		t.Error("model must not be called")
		return nil, nil
	})})
	reader := &admissionEvidenceReader{entered: make(chan struct{}, 9), release: make(chan struct{})}
	s.AnalysisService.findings = reader
	var slots []func()
	for range 8 {
		_, finish, err := s.beginAnalysisTask(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		slots = append(slots, finish)
	}
	caller, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
		for _, finish := range slots {
			finish()
		}
		_ = s.Close(context.Background())
	}()
	errors := make(chan error, 9)
	for range 9 {
		wg.Go(func() { _, err := s.AnalyzeFinding(caller, "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"); errors <- err })
	}
	close(reader.release)
	wg.Wait()
	close(errors)
	for err := range errors {
		if err == nil || PublicError(err).Code != "LLM_BUSY" {
			t.Fatalf("unexpected result: %v", err)
		}
	}
	if n := reader.reads.Load(); n != 0 {
		t.Fatalf("full analysis capacity still admitted %d evidence reads before returning LLM_BUSY", n)
	}
}
