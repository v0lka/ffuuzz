package recorder

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

// Slow SQL cannot consume unbounded jobs or bytes, including its active payload.
func TestGRPCCaptureBoundsAdmissionAndAccountsForRejections(t *testing.T) {
	for _, bytesLimit := range []bool{false, true} {
		t.Run(map[bool]string{false: "count", true: "bytes"}[bytesLimit], func(t *testing.T) {
			rec := NewDBRecorder(nil, nil, zerolog.Nop())
			entered, release := make(chan struct{}), make(chan struct{})
			first := true
			rpc := rec.GRPCRecorder(grpcRecordingFunc(func(ctx context.Context, _ string, _ *model.GRPCReplayResult) (*model.GRPCRecording, error) {
				if first {
					first = false
					close(entered)
					select {
					case <-release:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
				}
				return &model.GRPCRecording{}, nil
			}), nil)
			t.Cleanup(func() { _ = rpc.Close(context.Background()) })
			makeResult := func() *model.GRPCReplayResult {
				r := &model.GRPCReplayResult{}
				if bytesLimit {
					r.Exchange.Requests = []model.GRPCMessage{{Payload: make([]byte, 6<<20)}}
				}
				return r
			}
			if err := rpc.Submit("target", makeResult()); err != nil {
				t.Fatal(err)
			}
			<-entered
			accepted := 1
			for accepted < grpcCaptureJobs {
				err := rpc.Submit("target", makeResult())
				if errors.Is(err, errGRPCCaptureBusy) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				accepted++
			}
			if !bytesLimit {
				if err := rpc.Submit("target", makeResult()); !errors.Is(err, errGRPCCaptureBusy) {
					t.Fatal(err)
				}
			}
			s := rec.CaptureStatus()
			if s.InFlight != int64(accepted) || s.Failed != 1 || s.Saved != 0 {
				t.Fatal("queued captures are not accounted", s)
			}
			close(release)
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if err := rpc.Close(ctx); err != nil {
				t.Fatal(err)
			}
			s = rec.CaptureStatus()
			if s.Saved != int64(accepted) || s.InFlight != 0 {
				t.Fatal("accepted captures did not drain", s)
			}
			if err := rpc.Submit("target", makeResult()); !errors.Is(err, os.ErrClosed) {
				t.Fatal(err)
			}
			if rec.CaptureStatus().Failures.Closed != 1 {
				t.Fatal("closed capture was not counted")
			}
		})
	}
}

// The runtime deadline cancels an active write and settles queued capture counters.
func TestGRPCCaptureShutdownDeadlineCancelsPersistence(t *testing.T) {
	rec := NewDBRecorder(nil, nil, zerolog.Nop())
	entered := make(chan struct{})
	rpc := rec.GRPCRecorder(grpcRecordingFunc(func(ctx context.Context, _ string, _ *model.GRPCReplayResult) (*model.GRPCRecording, error) {
		close(entered)
		<-ctx.Done()
		return nil, ctx.Err()
	}), nil)
	if err := rpc.Submit("target", &model.GRPCReplayResult{}); err != nil {
		t.Fatal(err)
	}
	<-entered
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := rpc.Close(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	select {
	case <-rpc.done:
	case <-time.After(time.Second):
		t.Fatal("capture worker survived cancellation")
	}
	s := rec.CaptureStatus()
	if s.InFlight != 0 || s.Failed != 1 || s.Failures.Canceled != 1 {
		t.Fatal(s)
	}
}
