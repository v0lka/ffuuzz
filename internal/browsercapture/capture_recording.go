package browsercapture

import (
	"context"
	"errors"
	"net/url"
	"strconv"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

// Each capture owns its ID and synchronous write lifetime after client cancellation.
func (r *captureRun) record(ex model.Exchange, u *url.URL) error {
	r.writers.Add(1)
	defer r.writers.Done()
	r.change(func(s *model.BrowserCaptureSession) { s.Stats.Attempted++; s.Stats.InFlight++ })
	ctx, cancel := context.WithTimeout(context.Background(), r.svc.opts.WriteTimeout)
	defer cancel()
	var err error
	select {
	case r.slots <- struct{}{}:
		defer func() { <-r.slots }()
	case <-ctx.Done():
		err = ctx.Err()
	}
	if err == nil {
		if u == nil {
			err = fail("INVALID_CAPTURE")
		} else {
			port := 80
			if u.Scheme == "https" {
				port = 443
			}
			if u.Port() != "" {
				port, _ = strconv.Atoi(u.Port())
			}
			path := u.EscapedPath()
			if path == "" {
				path = "/"
			}
			ex.Request.Path = path
			ex.Request.Query = u.RawQuery
			ex.Request.ForceQuery = u.ForceQuery
			id := uuid.NewSHA1(uuid.NameSpaceURL, []byte("manual-browser:"+r.id+":"+ex.RequestID)).String()
			record := model.RecordingSession{ID: id, SchemaVersion: 1, Kind: model.RecordingIndependent, Source: "proxy", CreatedAt: ex.StartedAt, Target: model.TargetInfo{Scheme: u.Scheme, Host: u.Hostname(), Port: port, Path: path}, Entries: []model.Exchange{ex}, EntryCount: 1}
			// Retry only the same immutable capture identity after an uncertain ACK.
			for attempt := 0; attempt < 2; attempt++ {
				err = r.svc.store.Append(ctx, r.id, record)
				if err == nil || ctx.Err() != nil || errors.Is(err, model.ErrStorageLimit) {
					break
				}
			}
		}
	}
	r.change(func(s *model.BrowserCaptureSession) {
		s.Stats.InFlight--
		if err == nil {
			s.Stats.Saved++
		} else {
			s.Stats.Failed++
			s.Partial = true
		}
		if ex.Request.BodyTruncated || ex.Response.BodyTruncated {
			s.Stats.Truncated++
			s.Partial = true
		}
	})
	if err != nil {
		reason := "CAPTURE_WRITE_FAILED"
		if errors.Is(err, model.ErrStorageLimit) {
			reason = "STORAGE_LIMIT"
		}
		r.requestStop(reason)
	}
	return err
}
