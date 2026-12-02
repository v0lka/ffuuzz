package browsercapture

import (
	"context"
	"errors"
	"reflect"
	"time"

	"ffuuzz/internal/model"
)

func copySession(in model.BrowserCaptureSession) model.BrowserCaptureSession {
	in.AllowedOrigins = append([]string(nil), in.AllowedOrigins...)
	if in.StartedAt != nil {
		t := *in.StartedAt
		in.StartedAt = &t
	}
	if in.CompletedAt != nil {
		t := *in.CompletedAt
		in.CompletedAt = &t
	}
	return in
}

func (r *captureRun) snapshot() *model.BrowserCaptureSession {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := copySession(r.session)
	return &out
}

func (r *captureRun) change(fn func(*model.BrowserCaptureSession)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	fn(&r.session)
	r.session.UpdatedAt = time.Now().UTC()
}

func (s *Service) observeStart(ctx context.Context, r *captureRun) (*model.BrowserCaptureSession, error) {
	select {
	case <-r.admitted:
		if r.acceptErr != nil {
			return nil, r.acceptErr
		}
		return r.snapshot(), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (r *captureRun) requestStop(reason string) {
	r.stopOnce.Do(func() {
		// Stop can race with a terminal update that still needs to be persisted.
		r.mu.Lock()
		switch r.session.Status {
		case "completed", "failed", "interrupted":
		default:
			r.session.Status = "stopping"
			r.session.Reason = reason
			r.session.UpdatedAt = time.Now().UTC()
		}
		r.mu.Unlock()
		close(r.stop)
		r.cancelPrepare()
	})
}

func (r *captureRun) blocked(code string) error { return r.blockedAt(code, "") }

func (r *captureRun) blockedAt(code, origin string) error {
	r.change(func(s *model.BrowserCaptureSession) {
		s.Stats.Blocked++
		s.LastBlockedReason = code
		s.LastBlockedOrigin = origin
		s.Partial = true
	})
	return fail(code)
}

func (r *captureRun) persist() error {
	snapshot := r.snapshot()
	ctx, cancel := context.WithTimeout(context.Background(), r.svc.opts.WriteTimeout)
	defer cancel()
	// Retry only the same progress snapshot, without relaunching or repeating capture.
	err := r.svc.store.Update(ctx, snapshot.ID, snapshot.BrowserCaptureProgress)
	if err != nil && snapshot.CompletedAt == nil && !errors.Is(err, model.ErrStorageLimit) && ctx.Err() == nil {
		err = r.svc.store.Update(ctx, snapshot.ID, snapshot.BrowserCaptureProgress)
	}
	if err == nil {
		return nil
	}
	// A lost terminal ACK is resolved from exact metadata, never by another launch.
	if snapshot.CompletedAt != nil {
		read, done := context.WithTimeout(context.Background(), time.Second)
		defer done()
		stored, readErr := r.svc.store.GetForSettlement(read, snapshot.ID)
		if readErr == nil && stored != nil && reflect.DeepEqual(stored.BrowserCaptureConfig, snapshot.BrowserCaptureConfig) && reflect.DeepEqual(stored.BrowserCaptureProgress, snapshot.BrowserCaptureProgress) {
			return nil
		}
	}
	return err
}
