package db

import (
	"context"
	"testing"
	"time"
)

func TestReleaseFailedStartReservationsRejectsUnsafeCutoff(t *testing.T) {
	// Invalid requests must fail before opening a transaction.
	for _, before := range []time.Time{{}, time.Now(), time.Now().Add(-time.Hour)} {
		if _, err := (&Database{}).ReleaseFailedStartReservations(context.Background(), before, true); err == nil {
			t.Fatal("unsafe cutoff accepted", before)
		}
	}
}
