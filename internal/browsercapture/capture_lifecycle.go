package browsercapture

import (
	"context"
	"errors"
	"os"
	"reflect"
	"time"

	"ffuuzz/internal/model"
)

func (r *captureRun) execute() {
	defer func() {
		r.svc.mu.Lock()
		if r.svc.active == r {
			r.svc.active = nil
			r.svc.last = r
		}
		r.svc.mu.Unlock()
		close(r.done)
	}()
	// Stop cancels preparation, but the bounded SQL admission must settle independently.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	stored, created, err := r.svc.store.Create(ctx, *r.snapshot())
	cancel()
	if err != nil {
		// An uncertain INSERT may exist despite its error; reconcile identity only.
		read, done := context.WithTimeout(context.Background(), time.Second)
		stored, readErr := r.svc.store.GetForSettlement(read, r.id)
		done()
		if readErr == nil && stored != nil && reflect.DeepEqual(stored.BrowserCaptureConfig, r.cfg) {
			r.mu.Lock()
			r.session = copySession(*stored)
			r.mu.Unlock()
			r.change(func(s *model.BrowserCaptureSession) {
				s.Status = "interrupted"
				s.Partial = true
				s.Reason = "START_ACCEPTANCE_UNCERTAIN"
				s.ProcessExited = true
				s.ProfileRemoved = true
				now := time.Now().UTC()
				s.CompletedAt = &now
			})
			var reconcile error
			for range 3 {
				reconcile = r.persist()
				if reconcile == nil {
					break
				}
			}
			if reconcile != nil {
				r.change(func(s *model.BrowserCaptureSession) { s.FinalizationPending = true })
				r.finishErr = fail("SESSION_FINALIZATION_FAILED")
			}
		} else {
			r.acceptErr = err
			if readErr == nil && stored != nil {
				r.acceptErr = fail("BROWSER_CAPTURE_CONFLICT")
			} else if !errors.Is(err, model.ErrStorageLimit) || readErr != nil || stored != nil {
				r.change(func(s *model.BrowserCaptureSession) {
					s.Status = "interrupted"
					s.Partial = true
					s.Reason = "START_ACCEPTANCE_UNCERTAIN"
					s.FinalizationPending = true
					s.ProcessExited = true
					s.ProfileRemoved = true
					now := time.Now().UTC()
					s.CompletedAt = &now
				})
				r.finishErr = fail("SESSION_FINALIZATION_FAILED")
			}
		}
		close(r.admitted)
		return
	}
	if !reflect.DeepEqual(stored.BrowserCaptureConfig, r.cfg) {
		r.acceptErr = fail("BROWSER_CAPTURE_CONFLICT")
		close(r.admitted)
		return
	}
	if !created {
		r.mu.Lock()
		r.session = copySession(*stored)
		r.mu.Unlock()
		close(r.admitted)
		return
	}
	close(r.admitted)
	var endpoint *Endpoint
	var process Process
	profile := ""
	reason := ""
	defer func() { r.finish(endpoint, process, profile, reason) }()
	select {
	case <-r.stop:
		return
	default:
	}
	checkCtx, checkCancel := context.WithTimeout(r.prepare, 15*time.Second)
	availability := r.svc.launcher.Check(checkCtx)
	// The preparation context distinguishes an explicit Stop from its own timeout.
	checkStopped := errors.Is(checkCtx.Err(), context.Canceled)
	checkCancel()
	if checkStopped {
		return
	}
	if !availability.Available {
		reason = availability.Code
		return
	}
	select {
	case <-r.stop:
		return
	default:
	}
	profile, err = os.MkdirTemp(r.svc.opts.ProfileRoot, "ffuuzz-manual-browser-")
	if err != nil {
		reason = "PROFILE_CREATE_FAILED"
		return
	}
	if err = os.Chmod(profile, 0700); err != nil {
		reason = "PROFILE_CREATE_FAILED"
		return
	}
	endpoint, err = r.svc.proxy(r.prepare, r.cfg, r.gate, r.record)
	if err != nil {
		if !errors.Is(err, context.Canceled) || r.prepare.Err() == nil {
			reason = "PROXY_START_FAILED"
		}
		return
	}
	if endpoint.stopped() {
		reason = "PROXY_FAILED"
		return
	}
	select {
	case <-r.stop:
		return
	default:
	}
	launchCtx, launchCancel := context.WithTimeout(r.prepare, 20*time.Second)
	r.mu.Lock()
	r.launching = true
	r.mu.Unlock()
	process, err = r.svc.launcher.Start(launchCtx, LaunchOptions{ProfileDir: profile, ProxyURL: endpoint.URL, TargetURL: r.cfg.TargetURL, SPKI: endpoint.SPKI})
	launchCancel()
	if err != nil {
		if errors.Is(err, context.Canceled) && r.prepare.Err() != nil {
			return
		}
		reason = "CHROME_LAUNCH_FAILED"
		var code *Error
		if errors.As(err, &code) {
			reason = code.Code
		}
		return
	}
	// A proxy failure during launch must not publish a healthy running session.
	if endpoint.stopped() {
		reason = "PROXY_FAILED"
		return
	}
	r.change(func(s *model.BrowserCaptureSession) {
		if s.Status == "starting" {
			s.Status = "running"
		}
		now := time.Now().UTC()
		s.StartedAt = &now
	})
	if err = r.persist(); err != nil {
		reason = "SESSION_WRITE_FAILED"
		return
	}
	timer := time.NewTimer(r.svc.opts.Duration)
	defer timer.Stop()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-endpoint.Done:
			reason = "PROXY_FAILED"
			return
		case <-process.Done():
			reason = "BROWSER_EXITED"
			if process.Err() != nil {
				reason = "CHROME_EXIT_FAILED"
			}
			return
		case <-timer.C:
			r.requestStop("DURATION_LIMIT")
			return
		case <-ticker.C:
			if err = r.persist(); err != nil {
				reason = "SESSION_WRITE_FAILED"
				return
			}
		}
	}
}

// One cleanup owner stops producers before joining accepted writers and SQL settlement.
func (r *captureRun) finish(endpoint *Endpoint, process Process, profile, reason string) {
	if reason != "" {
		r.requestStop(reason)
	} else {
		r.requestStop("USER_STOP")
	}
	cleanup, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if process != nil {
		// Preserve an exit already observed before the owner's termination signal.
		select {
		case <-process.Done():
			if reason == "" && process.Err() != nil {
				switch r.snapshot().Reason {
				case "USER_STOP", "APPLICATION_EXIT", "DURATION_LIMIT", "REQUEST_LIMIT":
					reason = "CHROME_EXIT_FAILED"
				}
			}
		default:
		}
		if err := process.Stop(cleanup); err != nil {
			r.finishErr = errors.Join(r.finishErr, err)
		}
		r.change(func(s *model.BrowserCaptureSession) { s.ProcessExited = process.Exited() })
	} else {
		r.change(func(s *model.BrowserCaptureSession) { s.ProcessExited = true })
	}
	if endpoint != nil {
		// Close must finish all producer callbacks before Wait can observe their completion.
		if err := endpoint.Close(cleanup); err != nil {
			r.finishErr = errors.Join(r.finishErr, err)
			r.finishErr = errors.Join(r.finishErr, endpoint.Close(context.Background()))
		}
		// Preserve a prior proxy failure even when Stop or browser exit won the select.
		if endpoint.Err != nil && endpoint.Err() != nil {
			reason = "PROXY_FAILED"
		}
	}
	r.change(func(s *model.BrowserCaptureSession) { s.Status = "flushing" })
	r.writers.Wait()
	// Provenance resolves an ACK lost during capture without counting a saved row twice.
	read, done := context.WithTimeout(context.Background(), time.Second)
	stored, readErr := r.svc.store.GetForSettlement(read, r.id)
	done()
	if readErr == nil && stored != nil {
		r.change(func(s *model.BrowserCaptureSession) {
			if stored.Stats.Saved > s.Stats.Saved {
				s.Stats.Saved = stored.Stats.Saved
			}
			if s.Stats.Attempted >= s.Stats.Saved {
				s.Stats.Failed = s.Stats.Attempted - s.Stats.Saved
			}
		})
	}
	if !r.snapshot().ProcessExited {
		r.finishErr = errors.Join(r.finishErr, fail("PROCESS_EXIT_UNCONFIRMED"))
		r.svc.mu.Lock()
		r.svc.poisoned = true
		r.svc.mu.Unlock()
	}
	if profile != "" && r.snapshot().ProcessExited {
		if err := os.RemoveAll(profile); err == nil {
			r.change(func(s *model.BrowserCaptureSession) { s.ProfileRemoved = true })
		} else {
			r.finishErr = errors.Join(r.finishErr, fail("PROFILE_CLEANUP_FAILED"))
		}
	} else if profile == "" {
		r.change(func(s *model.BrowserCaptureSession) { s.ProfileRemoved = true })
	}
	r.change(func(s *model.BrowserCaptureSession) {
		if reason != "" {
			s.Reason = reason
		}
		s.Status = "completed"
		if s.Stats.Requests > s.Stats.Attempted {
			s.Partial = true
			if s.Reason == "USER_STOP" || s.Reason == "BROWSER_EXITED" {
				s.Reason = "INCOMPLETE_CAPTURE"
			}
		}
		if !s.ProcessExited {
			s.Reason = "PROCESS_EXIT_UNCONFIRMED"
		}
		if s.Stats.Failed > 0 {
			s.Partial = true
		}
		if r.finishErr != nil || !s.ProcessExited || reason != "" && reason != "BROWSER_EXITED" {
			s.Status = "failed"
			s.Partial = true
		}
		if s.Reason == "CAPTURE_WRITE_FAILED" || s.Reason == "STORAGE_LIMIT" || s.Reason == "SESSION_WRITE_FAILED" {
			s.Status = "failed"
			s.Partial = true
		}
		now := time.Now().UTC()
		s.CompletedAt = &now
	})
	var finalErr error
	for attempt := 0; attempt < 3; attempt++ {
		finalErr = r.persist()
		if finalErr == nil {
			break
		}
	}
	if finalErr != nil {
		r.finishErr = errors.Join(r.finishErr, fail("SESSION_FINALIZATION_FAILED"))
		r.change(func(s *model.BrowserCaptureSession) { s.FinalizationPending = true; s.Partial = true })
	}
}
