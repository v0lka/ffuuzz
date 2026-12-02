package jobruntime

import (
	"context"
	"errors"
	"testing"
)

// Both read methods reject cancellation for existing and missing receipts.
func TestMemoryLedgerReadsRespectCanceledContexts(t *testing.T) {
	ledger := NewMemoryLedger()
	_, _, err := ledger.Claim(context.Background(), Operation{ID: "existing", KeyHash: "key", Kind: "test", Fingerprint: "same", Status: "QUEUED"})
	if err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, tc := range []struct{ id, key string }{{"existing", "key"}, {"missing", "missing"}} {
		if row, err := ledger.Get(canceled, tc.id); row != nil || !errors.Is(err, context.Canceled) {
			t.Fatal(row, err)
		}
		if row, err := ledger.Lookup(canceled, tc.key); row != nil || !errors.Is(err, context.Canceled) {
			t.Fatal(row, err)
		}
	}
	if row, err := ledger.Get(context.Background(), "existing"); err != nil || row == nil || row.ID != "existing" {
		t.Fatal("live read changed", row, err)
	}
	if row, err := ledger.Get(context.Background(), "missing"); err != nil || row != nil {
		t.Fatal("missing read changed", row, err)
	}
}
