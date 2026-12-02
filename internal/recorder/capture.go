package recorder

import (
	"context"
	"errors"
	"os"
	"sync"
	"time"

	"ffuuzz/internal/metrics"
	"ffuuzz/internal/model"
)

// One lock publishes a consistent attempted = saved + failed + in-flight snapshot.
type captureTracker struct {
	mu      sync.Mutex
	status  model.CaptureStatus
	backend string
}

func newCaptureTracker(backend string) *captureTracker {
	return &captureTracker{backend: backend, status: model.CaptureStatus{Available: true, Since: time.Now().UTC()}}
}

func (s *captureTracker) snapshot() model.CaptureStatus {
	s.mu.Lock()
	defer s.mu.Unlock()
	status := s.status
	if status.LastFailureAt != nil {
		at := *status.LastFailureAt
		status.LastFailureAt = &at
	}
	return status
}

func (s *captureTracker) begin() {
	s.mu.Lock()
	s.status.Attempted++
	s.status.InFlight++
	s.mu.Unlock()
	metrics.CaptureAttempts.WithLabelValues(s.backend).Inc()
}

func (s *captureTracker) finish(err error, reason model.CaptureFailureReason) {
	result := "saved"
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.InFlight--
	if err == nil {
		s.status.Saved++
	} else {
		if reason == "" {
			reason = captureFailureReason(err)
		}
		result = string(reason)
		s.status.Failed++
		now := time.Now().UTC()
		s.status.LastFailureAt = &now
		s.status.LastFailureReason = reason
		switch reason {
		case model.CaptureAdmissionTimeout:
			s.status.Failures.AdmissionTimeout++
		case model.CaptureWriteTimeout:
			s.status.Failures.WriteTimeout++
		case model.CaptureCanceled:
			s.status.Failures.Canceled++
		case model.CaptureStorageLimit:
			s.status.Failures.StorageLimit++
		case model.CaptureInvalidRecord:
			s.status.Failures.InvalidRecord++
		case model.CaptureClosed:
			s.status.Failures.Closed++
		default:
			s.status.Failures.WriteError++
		}
	}
	metrics.CaptureResults.WithLabelValues(s.backend, result).Inc()
}

func captureFailureReason(err error) model.CaptureFailureReason {
	switch {
	case errors.Is(err, context.Canceled):
		return model.CaptureCanceled
	case errors.Is(err, context.DeadlineExceeded):
		return model.CaptureWriteTimeout
	case errors.Is(err, model.ErrStorageLimit):
		return model.CaptureStorageLimit
	case errors.Is(err, os.ErrClosed):
		return model.CaptureClosed
	default:
		return model.CaptureWriteError
	}
}
