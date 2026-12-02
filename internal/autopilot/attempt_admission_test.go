package autopilot

import (
	"context"
	"errors"
	"testing"

	"ffuuzz/internal/autopilot/contract"
)

func TestAttemptAdmissionRejectsUnexecutableRunsBeforeReservation(t *testing.T) {
	for _, runs := range []int{1, 2, 21} {
		f, ledger, req := attemptFoundation(t)
		req.Runs = runs
		if _, err := f.service.ReserveReproductionAttempt(context.Background(), req); !errors.Is(err, contract.ErrInvalid) {
			t.Fatal("unexecutable attempt admitted", runs, err)
		}
		if len(ledger.records) != 0 {
			t.Fatal("rejected attempt consumed a reservation")
		}
		req.Runs = 3
		if _, err := f.service.ReserveReproductionAttempt(context.Background(), req); err != nil {
			t.Fatal("rejected draft consumed its retry key", err)
		}
	}
}
