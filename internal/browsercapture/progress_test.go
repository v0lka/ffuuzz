package browsercapture

import (
	"context"
	"errors"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

func TestProgressUsesCaptureWriteBudgetAndRetriesSameSnapshot(t *testing.T) {
	calls := 0
	store := &captureTestStore{update: func(ctx context.Context, id string, progress model.BrowserCaptureProgress) error {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) < 4*time.Second {
			t.Fatal("progress retained the shorter deadline")
		}
		calls++
		if calls == 1 {
			return errors.New("temporary write failure")
		}
		return nil
	}}
	run := &captureRun{svc: &Service{store: store, opts: Options{WriteTimeout: 5 * time.Second}}}
	if err := run.persist(); err != nil || calls != 2 {
		t.Fatal("transient progress failure stopped capture", err, calls)
	}
	store.update = func(context.Context, string, model.BrowserCaptureProgress) error {
		calls++
		return model.ErrStorageLimit
	}
	if err := run.persist(); !errors.Is(err, model.ErrStorageLimit) || calls != 3 {
		t.Fatal("storage limit was retried or ignored", err, calls)
	}
}
