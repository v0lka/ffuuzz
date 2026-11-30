package operations

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestImportAdmissionIsSharedAndRuntimeOwned(t *testing.T) {
	s := NewEphemeral(Config{})
	first, finish, err := s.BeginRecordingImport(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_, second, err := s.BeginRecordingImport(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.BeginRecordingImport(context.Background()); PublicError(err).Code != "BUSY" {
		t.Fatal(err)
	}
	// Shutdown cancels active leases and rejects admission before waiting for cleanup.
	s.BeginShutdown()
	select {
	case <-first.Done():
	case <-time.After(time.Second):
		t.Fatal("import missed runtime cancellation")
	}
	if _, _, err := s.BeginRecordingImport(context.Background()); PublicError(err).Code != "UNAVAILABLE" {
		t.Fatal(err)
	}
	finish()
	finish()
	second()
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(first.Err(), context.Canceled) {
		t.Fatal(first.Err())
	}
}

// Failed result persistence must not retain parsed/source inputs or import slots.
func TestImportReleasesAdmissionWhileReceiptIsReconciled(t *testing.T) {
	ledger := &unavailableTerminalLedger{MemoryLedger: NewMemoryLedger(), attempted: make(chan struct{})}
	s := NewEphemeral(Config{Ledger: ledger})
	defer func() { ledger.available.Store(true); _ = s.Close(context.Background()) }()
	in := ImportInput{Format: "json", Data: "malformed synthetic input"}
	receipt, err := s.SubmitRecordingImport(context.Background(), "failed-import", in, in)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-ledger.attempted:
	case <-time.After(2 * time.Second):
		t.Fatal("import did not reach result persistence")
	}
	// One slot can be borrowed while the just-completed import releases the other.
	_, first, err := s.BeginRecordingImport(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer first()
	deadline := time.Now().Add(2 * time.Second)
	for {
		_, second, err := s.BeginRecordingImport(context.Background())
		if err == nil {
			second()
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("result retry retained import slot", err)
		}
		time.Sleep(time.Millisecond)
	}
	before, err := s.Operation(context.Background(), receipt.ID)
	if err != nil || before.State().Terminal() {
		t.Fatal("test did not retain an unsettled receipt", before, err)
	}
	ledger.available.Store(true)
	for {
		current, err := s.Operation(context.Background(), receipt.ID)
		if err != nil {
			t.Fatal(err)
		}
		if current.Status == "FAILED" {
			break
		}
		if time.Now().After(deadline.Add(2 * time.Second)) {
			t.Fatal("known parse failure was abandoned", current)
		}
		time.Sleep(5 * time.Millisecond)
	}
}
