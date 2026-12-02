package operations

import (
	"context"
	"errors"
	"time"

	"ffuuzz/internal/completion"
	"ffuuzz/internal/operations/jobruntime"
	"github.com/google/uuid"
)

// Keep the frozen acceptance plan until commit acknowledgement and executor assignment agree.
type llmSubmission struct {
	fingerprint string
	gate        chan struct{}
	attempt     func(context.Context) (any, error)
	settle      func() error
	failure     error // A definite rejection fences late waiters on this submission's gate.
	reconciling bool  // Protected by admissionsMu, never held during storage calls.
}

type llmWork struct {
	kind, id  string
	limit     int
	deadline  time.Time
	terminal  bool
	queued    bool
	run       func(context.Context)
	interrupt func(context.Context, error) error
}

func (s *AnalysisService) forgetLLM(key string, item *llmSubmission) {
	s.admissionsMu.Lock()
	if s.admissions[key] == item {
		delete(s.admissions, key)
	}
	s.admissionsMu.Unlock()
}

// One gate arbitrates concurrent retries of the same receipt without repeating work.
func (s *AnalysisService) retryLLM(ctx context.Context, key string, item *llmSubmission) (any, error) {
	select {
	case item.gate <- struct{}{}:
		defer func() { <-item.gate }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if item.failure != nil {
		return nil, item.failure
	}
	if s.coordinator.Tasks.Context().Err() != nil {
		if err := item.settle(); err != nil {
			return nil, err
		}
		return nil, jobruntime.ErrClosed
	}
	value, err := item.attempt(ctx)
	if err == nil {
		return value, nil
	}
	if llmAdmissionRejected(err) {
		item.failure = err
		s.forgetLLM(key, item)
		return nil, err
	}
	s.admissionsMu.Lock()
	launch := !item.reconciling
	item.reconciling = true
	s.admissionsMu.Unlock()
	if launch {
		// Repeating the frozen receipt INSERT resolves an uncertain COMMIT, not a model call.
		// The retained registry bounds these workers; a second capacity check must
		// not strand a receipt whose INSERT may already have committed.
		startErr := s.coordinator.Tasks.Start("llm_acceptance", uuid.NewString(), 0, time.Time{}, func(ctx context.Context) {
			defer func() {
				// Once admission closes, look for an existing receipt without claiming one.
				if ctx.Err() != nil {
					_, err := s.retryLLM(s.coordinator.Tasks.CompletionContext(), key, item)
					if err != nil && err != jobruntime.ErrClosed && s.cfg.OnBackgroundError != nil {
						s.cfg.OnBackgroundError(err)
					}
				}
			}()
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					attempt, cancel := context.WithTimeout(ctx, 3*time.Second)
					_, retryErr := s.retryLLM(attempt, key, item)
					cancel()
					if retryErr == nil {
						return
					}
					s.admissionsMu.Lock()
					retained := s.admissions[key] == item
					s.admissionsMu.Unlock()
					if !retained {
						return
					}
				}
			}
		})
		if startErr == jobruntime.ErrClosed {
			// The submitting request still owns the gate and the completion budget.
			startErr = item.settle()
		}
		if startErr != nil && s.cfg.OnBackgroundError != nil {
			s.cfg.OnBackgroundError(startErr)
		}
	}
	return nil, err
}

// Domain rejections have a known outcome; transport failures may hide a committed receipt.
func llmAdmissionRejected(err error) bool {
	switch PublicError(err).Kind {
	case KindInvalid, KindUnprocessable, KindConflict, KindNotFound, KindBusy, KindStorageLimit:
		return true
	}
	return false
}

func (s *AnalysisService) pendingLLM(ctx context.Context, key, fingerprint string) (any, bool, error) {
	s.admissionsMu.Lock()
	item := s.admissions[key]
	s.admissionsMu.Unlock()
	if item == nil {
		return nil, false, nil
	}
	if item.fingerprint != fingerprint {
		return nil, true, Fail("IDEMPOTENCY_CONFLICT", "request key was already used with different arguments", KindConflict)
	}
	admission, finish, err := s.coordinator.Tasks.Begin(ctx, "llm_acceptance_request", 16, 20*time.Second)
	if err != nil {
		return nil, true, jobruntime.TaskError(err, Fail("UNAVAILABLE", "analysis service is shutting down", KindUnavailable), Fail("BUSY", "LLM acceptance capacity reached", KindBusy))
	}
	defer finish()
	value, err := s.retryLLM(admission, key, item)
	return value, true, err
}

// Typed callers share receipt reconciliation while keeping protocol-specific results.
func acceptLLM[T any](s *AnalysisService, ctx context.Context, key, fingerprint string, claim, read func(context.Context) (*T, error), work func(*T) llmWork) (*T, error) {
	s.admissionsMu.Lock()
	if s.admissions == nil {
		s.admissions = make(map[string]*llmSubmission)
	}
	item := s.admissions[key]
	if item == nil {
		if len(s.admissions) >= 16 {
			s.admissionsMu.Unlock()
			return nil, Fail("BUSY", "LLM receipt reconciliation capacity reached", KindBusy)
		}
		item = &llmSubmission{fingerprint: fingerprint, gate: make(chan struct{}, 1)}
		var accepted *T
		item.attempt = func(ctx context.Context) (any, error) {
			if accepted != nil {
				return accepted, nil
			}
			stored, err := claim(ctx)
			if err != nil {
				return nil, err
			}
			if stored == nil {
				return nil, errors.New("LLM storage returned no receipt")
			}
			job := work(stored)
			if job.terminal {
				accepted = stored
				s.forgetLLM(key, item)
				return stored, nil
			}
			err = s.coordinator.Tasks.Start(job.kind, job.id, job.limit, job.deadline, func(ctx context.Context) {
				defer s.forgetLLM(key, item)
				job.run(ctx)
			})
			if err != nil {
				if finishErr := completion.Retry(s.coordinator.Tasks.CompletionContext(), func(write context.Context) error {
					return job.interrupt(write, err)
				}, s.cfg.OnBackgroundError); finishErr != nil {
					return nil, finishErr
				}
				s.forgetLLM(key, item)
			}
			accepted = stored
			return stored, nil
		}
		item.settle = func() error {
			if accepted != nil {
				return nil
			}
			// Read only the reserved identity, then persist the known unstarted outcome.
			err := completion.Retry(s.coordinator.Tasks.CompletionContext(), func(write context.Context) error {
				stored, err := read(write)
				if err != nil {
					return err
				}
				if stored == nil {
					return errors.New("LLM receipt is not visible during shutdown")
				}
				job := work(stored)
				if !job.terminal {
					if !job.queued {
						return completion.Permanent(errors.New("LLM receipt is not queued during shutdown"))
					}
					if err := job.interrupt(write, jobruntime.ErrClosed); err != nil {
						return err
					}
				}
				accepted = stored
				return nil
			}, s.cfg.OnBackgroundError)
			if err == nil {
				s.forgetLLM(key, item)
			}
			return err
		}
		s.admissions[key] = item
	}
	s.admissionsMu.Unlock()
	if item.fingerprint != fingerprint {
		return nil, Fail("IDEMPOTENCY_CONFLICT", "request key was already used with different arguments", KindConflict)
	}
	value, err := s.retryLLM(ctx, key, item)
	if err != nil {
		return nil, err
	}
	return value.(*T), nil
}
