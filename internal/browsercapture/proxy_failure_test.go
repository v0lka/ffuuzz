package browsercapture

import (
	"context"
	"net/http"
	"net/url"
	"os"
	"sync"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/model"
)

// A failed endpoint keeps its outcome independently of observing or closing it.
func captureFailureEndpoint() (*Endpoint, func()) {
	done := make(chan struct{})
	endpoint := &Endpoint{URL: "http://127.0.0.1:23456", Done: done,
		Err: func() error {
			select {
			case <-done:
				return fail("PROXY_FAILED")
			default:
				return nil
			}
		}, Close: func(context.Context) error { return nil }}
	return endpoint, sync.OnceFunc(func() { close(done) })
}

func installCaptureEndpoint(h *captureHarness, endpoint *Endpoint) {
	h.service.proxy = func(_ context.Context, _ model.BrowserCaptureConfig, gate func(context.Context, *http.Request) error, record func(model.Exchange, *url.URL) error) (*Endpoint, error) {
		h.callbacks <- captureCallbacks{gate: gate, record: record}
		return endpoint, nil
	}
}

// Failures cannot launch against an already dead proxy or masquerade as successful Stop/exit.
func TestCaptureProxyFailureAtLifecycleBoundaries(t *testing.T) {
	for _, phase := range []string{"before_launch", "during_launch", "running", "stop_race", "exit_race"} {
		t.Run(phase, func(t *testing.T) {
			h := newCaptureHarness(t, nil)
			endpoint, failProxy := captureFailureEndpoint()
			installCaptureEndpoint(h, endpoint)
			var runningWrites atomic.Int64
			entered, released := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(released) })
			defer release()
			h.store.update = func(_ context.Context, id string, progress model.BrowserCaptureProgress) error {
				if progress.Status == "running" {
					runningWrites.Add(1)
					if phase == "stop_race" || phase == "exit_race" {
						close(entered)
						<-released
					}
				}
				h.store.saveProgress(id, progress)
				return nil
			}
			if phase == "before_launch" {
				failProxy()
			}
			if phase == "during_launch" {
				h.launcher.start = func(context.Context, LaunchOptions) (Process, error) {
					failProxy()
					return h.process, nil
				}
			}
			if _, err := h.service.Start(context.Background(), captureConfig(captureID)); err != nil {
				t.Fatal(err)
			}
			if phase == "running" {
				awaitCaptureStatus(t, h.service, captureID, "running")
				failProxy()
			}
			if phase == "stop_race" || phase == "exit_race" {
				waitCaptureValue(t, entered)
				failProxy()
				if phase == "stop_race" {
					if _, err := h.service.Stop(context.Background(), captureID); err != nil {
						t.Fatal(err)
					}
				} else {
					h.process.exit(nil)
				}
				release()
			}
			row := joinCapture(t, h.service, captureID)
			if row.Status != "failed" || row.Reason != "PROXY_FAILED" || !row.Partial || !row.ProcessExited || !row.ProfileRemoved || row.FinalizationPending {
				t.Fatalf("proxy failure was lost: %+v", row)
			}
			if phase == "before_launch" && h.launcher.starts.Load() != 0 {
				t.Fatal("browser launched against a stopped proxy")
			}
			if (phase == "before_launch" || phase == "during_launch") && runningWrites.Load() != 0 {
				t.Fatal("failed preparation published a running session")
			}
			if phase != "before_launch" && h.process.stopCalls.Load() != 1 {
				t.Fatal("proxy failure did not stop its owned browser")
			}
		})
	}
}

// Failure stops new traffic while preserving a previously accepted database write.
func TestCaptureProxyFailureDrainsAcceptedWriter(t *testing.T) {
	entered, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	defer release()
	h := newCaptureHarness(t, func(h *captureHarness, _ *Options) {
		h.store.append = func(ctx context.Context, _ model.RecordingSession) error {
			close(entered)
			<-released
			return ctx.Err()
		}
	})
	endpoint, failProxy := captureFailureEndpoint()
	installCaptureEndpoint(h, endpoint)
	callbacks := startCapture(t, h, captureID)
	options := waitCaptureValue(t, h.launcher.options)
	request := captureRequest(t, "https://target.test/accepted")
	if err := callbacks.gate(context.Background(), request); err != nil {
		t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() { written <- callbacks.record(model.Exchange{RequestID: "accepted"}, request.URL) }()
	waitCaptureValue(t, entered)
	failProxy()
	row := awaitCaptureStatus(t, h.service, captureID, "flushing")
	if row.CompletedAt != nil || row.Stats.InFlight != 1 || !h.process.Exited() {
		t.Fatalf("failure abandoned the accepted writer: %+v", row)
	}
	if _, err := os.Stat(options.ProfileDir); err != nil {
		t.Fatal("profile removed before writer drain", err)
	}
	release()
	if err := waitCaptureValue(t, written); err != nil {
		t.Fatal(err)
	}
	row = joinCapture(t, h.service, captureID)
	if row.Status != "failed" || row.Reason != "PROXY_FAILED" || row.Stats.Saved != 1 || row.Stats.Failed != 0 || !row.ProfileRemoved {
		t.Fatalf("final result lost failure or saved capture: %+v", row)
	}
}
