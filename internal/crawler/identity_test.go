package crawler

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"ffuuzz/internal/model"
)

// UUID aliases must cancel active work rather than fall back to a stored row.
func TestCrawlUUIDAliasesAddressActiveJob(t *testing.T) {
	const id = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	for _, alias := range []string{strings.ToUpper(id), "urn:uuid:" + id, "{" + id + "}", strings.ReplaceAll(id, "-", "")} {
		t.Run(alias, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			job := model.CrawlJob{ID: id, Status: model.CrawlRunning}
			jobs := &lifecycleJobs{rows: map[string]model.CrawlJob{id: job}}
			s := New(jobs, nil, nil, "", zerolog.Nop())
			s.active[id] = &run{svc: s, job: job, ctx: ctx, cancel: cancel}
			if current, err := s.Get(context.Background(), alias); err != nil || current == nil || current.ID != id {
				t.Fatal("alias did not address active state", current, err)
			}
			stopped, err := s.Stop(context.Background(), alias)
			if err != nil || stopped == nil || stopped.Status != model.CrawlStopping || ctx.Err() == nil {
				t.Fatal("alias did not cancel the active job", stopped, err, ctx.Err())
			}
			closeLifecycleService(t, s)
		})
	}
}

// A reservation is stoppable before its initial row becomes visible to readers.
func TestStopCrawlCancelsPendingCreation(t *testing.T) {
	type pendingCreate struct {
		id  string
		ctx context.Context
	}
	entered := make(chan pendingCreate, 1)
	jobs := &lifecycleJobs{rows: make(map[string]model.CrawlJob), create: func(ctx context.Context, job model.CrawlJob) error {
		entered <- pendingCreate{job.ID, ctx}
		<-ctx.Done()
		return ctx.Err()
	}}
	s := New(jobs, nil, nil, "", zerolog.Nop())
	t.Cleanup(func() { closeLifecycleService(t, s) })
	started := make(chan error, 1)
	go func() {
		_, err := s.Start(context.Background(), model.CrawlConfig{TargetURL: "http://target.invalid"})
		started <- err
	}()
	pending := <-entered
	if _, err := s.Stop(context.Background(), strings.ToUpper(pending.id)); err != nil {
		t.Fatal(err)
	}
	waitLifecycleSignal(t, pending.ctx.Done())
	if err := <-started; !errors.Is(err, context.Canceled) {
		t.Fatal("pending creation was accepted after stop", err)
	}
}
