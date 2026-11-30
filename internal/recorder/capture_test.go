package recorder

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

// Count acknowledgements, preserving causes privately without exposing error text.
func TestCaptureStatusClassifiesOutcomes(t *testing.T) {
	cause := errors.New("PRIVATE_DB_PATH_AND_TOKEN")
	var outcome error
	calls := 0
	rec := NewDBRecorder(&mockRecordingInserter{findOrAppendFn: func(context.Context, model.RecordingSession) (string, bool, error) {
		calls++
		return "id", false, outcome
	}}, nil, zerolog.Nop())
	tx := &TxRecord{URL: "https://private.test/path?token=SECRET", Method: "GET"}
	for _, err := range []error{nil, model.ErrStorageLimit, context.DeadlineExceeded, context.Canceled, cause} {
		outcome = err
		if got := rec.Record(tx); !errors.Is(got, err) {
			t.Fatal(got, err)
		}
	}
	if err := rec.Record(nil); err == nil {
		t.Fatal("nil record accepted")
	}
	if err := rec.Record(&TxRecord{URL: "://bad"}); err == nil {
		t.Fatal("invalid URL accepted")
	}
	s := rec.CaptureStatus()
	if s.Attempted != 7 || s.Saved != 1 || s.Failed != 6 || s.InFlight != 0 || s.Since.IsZero() || !s.Available {
		t.Fatal(s)
	}
	f := s.Failures
	if f.WriteError != 1 || f.StorageLimit != 1 || f.WriteTimeout != 1 || f.Canceled != 1 || f.InvalidRecord != 2 || calls != 5 {
		t.Fatal(s, calls)
	}
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"PRIVATE_", "SECRET", "private.test"} {
		if strings.Contains(string(data), secret) {
			t.Fatal("secret escaped into status")
		}
	}
	// Callers cannot mutate the timestamp retained by the next status snapshot.
	*s.LastFailureAt = time.Time{}
	if rec.CaptureStatus().LastFailureAt.IsZero() {
		t.Fatal("snapshot aliases internal state")
	}
}

// Saturated admission is visible while accepted writes are still in flight.
func TestCaptureStatusCountsAdmissionTimeoutAndConcurrentCompletion(t *testing.T) {
	entered, release := make(chan struct{}, 8), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	defer unblock()
	rec := NewDBRecorder(&mockRecordingInserter{findOrAppendFn: func(ctx context.Context, _ model.RecordingSession) (string, bool, error) {
		entered <- struct{}{}
		select {
		case <-release:
			return "id", false, nil
		case <-ctx.Done():
			return "", false, ctx.Err()
		}
	}}, nil, zerolog.Nop())
	tx := &TxRecord{URL: "https://example.test/", Method: "GET"}
	done := make(chan error, 8)
	for range 8 {
		go func() { done <- rec.Record(tx) }()
	}
	for range 8 {
		select {
		case <-entered:
		case <-time.After(time.Second):
			t.Fatal("store not reached")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := rec.record(ctx, tx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	s := rec.CaptureStatus()
	if s.Attempted != 9 || s.InFlight != 8 || s.Failed != 1 || s.Failures.AdmissionTimeout != 1 {
		t.Fatal(s)
	}
	unblock()
	for range 8 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	s = rec.CaptureStatus()
	if s.Attempted != s.Saved+s.Failed+s.InFlight || s.Saved != 8 || s.InFlight != 0 {
		t.Fatal(s)
	}
}

// The write timeout is separate from timeout while waiting for recorder admission.
func TestCaptureStatusCountsStoreTimeout(t *testing.T) {
	rec := NewDBRecorder(&mockRecordingInserter{findOrAppendFn: func(ctx context.Context, _ model.RecordingSession) (string, bool, error) {
		<-ctx.Done()
		return "", false, ctx.Err()
	}}, nil, zerolog.Nop())
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := rec.record(ctx, &TxRecord{URL: "https://example.test/"}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if s := rec.CaptureStatus(); s.Failures.WriteTimeout != 1 || s.Failures.AdmissionTimeout != 0 {
		t.Fatal(s)
	}
}

// File-limit and closed-file failures are counted just like database failures.
func TestJSONLCaptureStatus(t *testing.T) {
	rec, err := NewJSONL(filepath.Join(t.TempDir(), "capture.jsonl"), 2048)
	if err != nil {
		t.Fatal(err)
	}
	tx := &TxRecord{URL: "https://example.test/"}
	if err = rec.Record(tx); err != nil {
		t.Fatal(err)
	}
	large := *tx
	large.ReqBody = strings.Repeat("a", 2048)
	if err = rec.Record(&large); !errors.Is(err, model.ErrStorageLimit) {
		t.Fatal(err)
	}
	if err = rec.Close(); err != nil {
		t.Fatal(err)
	}
	if err = rec.Record(tx); err == nil {
		t.Fatal("closed file accepted record")
	}
	status := rec.(interface{ CaptureStatus() model.CaptureStatus }).CaptureStatus()
	if status.Saved != 1 || status.Failed != 2 || status.Failures.Closed != 1 || status.Failures.StorageLimit != 1 {
		t.Fatal(status)
	}
}
