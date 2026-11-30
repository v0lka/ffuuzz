package autopilot

import (
	"context"
	"errors"
	"time"

	"ffuuzz/internal/autopilot/contract"
)

// cleanupAttempts resolves only this delegation's accepted work. It never
// starts preparation or execution and never touches a manual reproduction.
func (h *TriageHost) cleanupAttempts(ctx context.Context, binding RoleBinding) error {
	// Only an admitted cleanup lease may work without readable input bytes.
	check := h.assertBinding
	if h.service.admittedControl(ctx) {
		check = h.assertDelegation
	}
	var owned []contract.ReproductionAttempt
	_, err := check(ctx, binding)
	if err == nil {
		owned, err = h.ownedAttempts(ctx, binding)
	}
	if err != nil {
		if ctx.Err() != nil {
			return contract.ErrInterrupted
		}
		return err
	}
	// Cancel every owned attempt before waiting for any one I/O path to exit.
	// A failed acknowledgement is resolved by the later authoritative read.
	for _, record := range owned {
		if !record.State.Terminal() {
			// The completed metadata read already established this binding's
			// ownership. Stop local preparation/traffic even if a later journal
			// read or write fails before Cancel's durable mutation callback.
			if record.Epoch == h.service.epoch {
				h.service.requestAttemptTrafficCancel(binding.TaskID, record.ID)
			}
			_ = h.cancelAttemptForCleanup(ctx, binding, record.ID)
		}
	}
	for _, record := range owned {
		if err := h.waitAttemptExit(ctx, binding.TaskID, record.ID); err != nil {
			return contract.ErrInterrupted
		}
		if ctx.Err() != nil {
			return contract.ErrInterrupted
		}
		current, err := h.service.GetReproductionAttempt(ctx, binding.TaskID, record.ID)
		if err != nil || !triageOwnsAttempt(binding, current) {
			return contract.ErrInterrupted
		}
		settled, err := h.service.ReconcileReproductionAttempt(ctx, ExecuteAttemptRequest{TaskID: binding.TaskID, AttemptID: current.ID, ClaimID: current.ClaimID})
		if err != nil || settled == nil || !triageOwnsAttempt(binding, settled) || !settled.State.Terminal() {
			return contract.ErrInterrupted
		}
	}
	return nil
}

func (h *TriageHost) cancelAttemptForCleanup(ctx context.Context, binding RoleBinding, id string) error {
	// Share the task Stop receipt identity; additional observers must not spend
	// the attempt's prepaid metadata headroom on another cancellation identity.
	key := "stop/attempt/" + id
	for retry := 0; retry < 5 && ctx.Err() == nil; retry++ {
		record, err := h.service.GetReproductionAttempt(ctx, binding.TaskID, id)
		if err != nil {
			return err
		}
		if !triageOwnsAttempt(binding, record) {
			return contract.ErrPermission
		}
		if record.State.Terminal() {
			return nil
		}
		view, err := h.service.Get(ctx, binding.TaskID)
		if err != nil {
			return err
		}
		_, err = h.service.CancelReproductionAttempt(ctx, AttemptRequest{Command: Command{TaskID: binding.TaskID, Key: key, ExpectedRevision: view.Document.Task.Revision}, AttemptID: id})
		if err == nil {
			return nil
		}
		if !errors.Is(err, contract.ErrConflict) {
			return err
		}
	}
	return contract.ErrInterrupted
}

// waitAttemptExit observes actual local ownership, not merely a terminal row.
// Traffic bindings without a lifecycle have no done channel, so their release
// is observed with a bounded timer. No lock is held while waiting or doing I/O.
func (h *TriageHost) waitAttemptExit(ctx context.Context, taskID, id string) error {
	ticker := time.NewTicker(5 * time.Millisecond)
	defer ticker.Stop()
	key := taskID + "/" + id
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h.service.mu.Lock()
		run, traffic := h.service.attemptRuns[key], h.service.attemptTraffic[key]
		idle := run == nil && (traffic == nil || !traffic.active)
		var done <-chan struct{}
		if run != nil {
			done = run.done
		}
		h.service.mu.Unlock()
		if idle {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-done:
		case <-ticker.C:
		}
	}
}
