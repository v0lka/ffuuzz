package crawler

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ffuuzz/internal/browserinstall"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

func TestBrowserSelectionFailureDoesNotCreateAJobOrBlockHTTP(t *testing.T) {
	jobs := &lifecycleJobs{rows: map[string]model.CrawlJob{}}
	proxyCalled := make(chan struct{}, 1)
	s := New(jobs, nil, func(context.Context, model.CrawlConfig, func(context.Context, *http.Request) error, func(model.Exchange, *url.URL) error) (*ProxyEndpoint, error) {
		proxyCalled <- struct{}{}
		return nil, errors.New("fixture proxy failure")
	}, "relative-browser", zerolog.Nop())
	defer closeLifecycleService(t, s)
	if _, err := s.Start(context.Background(), model.CrawlConfig{TargetURL: "http://example.test/", Mode: "browser"}); !errors.Is(err, ErrBrowserUnavailable) || !errors.Is(err, browserinstall.ErrPathRequired) {
		t.Fatal("invalid browser was accepted", err)
	}
	if len(jobs.rows) != 0 || len(s.Activity()) != 0 {
		t.Fatal("failed detection left a durable or active job")
	}
	if _, err := s.Start(context.Background(), model.CrawlConfig{TargetURL: "http://example.test/", Mode: "http"}); err != nil {
		t.Fatal("browser selection blocked HTTP crawling", err)
	}
	waitLifecycleSignal(t, proxyCalled)
}

func TestSelectedCustomBrowserIsRetainedAndItsTrustIsLogged(t *testing.T) {
	path := filepath.Join(t.TempDir(), "PRIVATE_BROWSER_PATH")
	if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 99\n"), 0700); err != nil {
		t.Fatal(err)
	}
	path, err := filepath.EvalSymlinks(path)
	if err != nil {
		t.Fatal(err)
	}
	jobs := &lifecycleJobs{rows: map[string]model.CrawlJob{}}
	entered, release := make(chan struct{}), make(chan struct{})
	var logs bytes.Buffer
	s := New(jobs, nil, func(context.Context, model.CrawlConfig, func(context.Context, *http.Request) error, func(model.Exchange, *url.URL) error) (*ProxyEndpoint, error) {
		close(entered)
		<-release
		return nil, errors.New("fixture proxy failure")
	}, path, zerolog.New(&logs))
	defer closeLifecycleService(t, s)
	defer close(release)
	job, err := s.Start(context.Background(), model.CrawlConfig{TargetURL: "http://example.test/", Mode: "browser"})
	if err != nil {
		t.Fatal(err)
	}
	waitLifecycleSignal(t, entered)
	s.mu.Lock()
	selected := s.active[job.ID].browser
	s.mu.Unlock()
	if selected.Executable != path || selected.Verified {
		t.Fatal("browser selection was not retained", selected)
	}
	if !strings.Contains(logs.String(), "publisher is not verified") || strings.Contains(logs.String(), "PRIVATE_BROWSER_PATH") {
		t.Fatal("operator trust was not identified safely", logs.String())
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	r := &run{ctx: context.Background(), browser: selected}
	if err := r.browse(); !errors.Is(err, browserinstall.ErrConfiguredUnavailable) {
		t.Fatal("launch did not recheck its selected browser", err)
	}
}
