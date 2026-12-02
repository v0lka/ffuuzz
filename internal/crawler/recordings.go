package crawler

import (
	"context"
	"net/url"
	"strconv"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

func (r *run) record(ex model.Exchange, u *url.URL) error {
	if r.isRobotsPolicyRead(ex.Request.Method, u) {
		return nil
	}
	// Accepted responses outlive execution, within the shared completion boundary.
	ctx, cancel := context.WithTimeout(r.svc.completionCtx, 5*time.Second)
	defer cancel()
	if err := r.lockRecords(ctx); err != nil {
		return r.recordFailure(err)
	}
	defer r.unlockRecords()
	ex.Request.Path = u.EscapedPath()
	if ex.Request.Path == "" {
		ex.Request.Path = "/"
	}
	ex.Request.Query = u.RawQuery
	entries := make([]model.Exchange, 0, len(r.prefix)+1)
	target, _ := url.Parse(r.cfg.TargetURL)
	if origin(u) == origin(target) {
		for _, p := range r.prefix {
			entries = append(entries, model.CloneExchange(p))
		}
	}
	entries = append(entries, model.CloneExchange(ex))
	port := 80
	if u.Scheme == "https" {
		port = 443
	}
	if u.Port() != "" {
		port, _ = strconv.Atoi(u.Port())
	}
	id := uuid.NewSHA1(uuid.NameSpaceURL, []byte("crawl:"+r.job.ID+":"+ex.RequestID)).String()
	// Authentication prefixes belong to this scenario, not to an endpoint basket.
	sess := model.RecordingSession{SchemaVersion: 1, ID: id, Kind: model.RecordingScenario, Source: "crawl", CreatedAt: ex.StartedAt, Target: model.TargetInfo{Scheme: u.Scheme, Host: u.Hostname(), Port: port, Path: ex.Request.Path}, Entries: entries, EntryCount: len(entries)}
	recordingID, err := r.svc.recordings.AppendCrawlSession(ctx, r.job.ID, sess)
	if err != nil {
		return r.recordFailure(err)
	}
	r.update(func(j *model.CrawlJob) {
		found := false
		for _, saved := range j.RecordingIDs {
			if saved == recordingID {
				found = true
				break
			}
		}
		if !found {
			j.Stats.Recorded++
			j.RecordingIDs = append(j.RecordingIDs, recordingID)
		}
		if ex.Request.BodyTruncated || ex.Response.BodyTruncated {
			j.Partial = true
		}
	})
	if r.login.Load() {
		r.prefix = append(r.prefix, model.CloneExchange(ex))
	}
	return nil
}

func (r *run) lockRecords(ctx context.Context) error {
	r.mu.Lock()
	if r.recordSlots == nil {
		r.recordSlots = make(chan struct{}, 1)
	}
	slots := r.recordSlots
	r.mu.Unlock()
	select {
	case slots <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-slots
			return err
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (r *run) unlockRecords() { <-r.recordSlots }

func (r *run) recordFailure(err error) error {
	r.update(func(j *model.CrawlJob) {
		if j.CompletedAt != nil {
			return
		}
		j.Stats.Errors++
		j.Partial = true
		j.Status = model.CrawlFailed
		j.Messages = appendBounded(j.Messages, "recording persistence failed")
	})
	r.cancel()
	return err
}
