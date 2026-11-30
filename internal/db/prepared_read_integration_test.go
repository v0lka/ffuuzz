package db

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

// TestLivePreparedReadEquivalence covers optional entries, truncation and bound values.
func TestLivePreparedReadEquivalence(t *testing.T) {
	fixture := newFindingReadFixture(t, 200)
	d := fixture.db
	ctx := context.Background()
	logger := zerolog.Nop()
	plain, prepared := NewRecordingStore(d.DB, logger), d.NewRecordingStore(logger)

	// Empty, small and larger sequences must retain the full existing model.
	for _, count := range []int{0, 1, 16} {
		id := preparedRecordingFixture(t, d, count)
		for _, entries := range []bool{false, true} {
			for _, capBytes := range []int{0, 1, 5, 1024} {
				want, err := plain.GetByID(ctx, id, entries, capBytes)
				if err != nil {
					t.Fatal(err)
				}
				got, err := prepared.GetByID(ctx, id, entries, capBytes)
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("model changed for entries=%v cap=%d: %v", entries, capBytes, err)
				}
			}
		}
	}
	if missing, err := prepared.GetByID(ctx, uuid.NewString(), true, 0); err != nil || missing != nil {
		t.Fatalf("missing recording changed: %v %v", missing, err)
	}
	if _, err := prepared.GetByID(ctx, "invalid-uuid", true, 0); err == nil {
		t.Fatal("invalid recording ID accepted")
	}

	// Parameter values stay data, including strings that resemble SQL syntax.
	fs := d.NewFindingStore(logger)
	for _, tc := range []struct {
		campaign, signature string
		want                bool
	}{
		{fixture.campaignIDs[9], fixture.signature, true},
		{fixture.campaignIDs[0], fixture.signature, false},
		{fixture.campaignIDs[9], "absent", false},
		{fixture.campaignIDs[9], "' OR 1=1 --", false},
	} {
		got, err := fs.ExistsBySignature(ctx, tc.campaign, tc.signature)
		if err != nil || got != tc.want {
			t.Fatalf("signature result=%v, want %v: %v", got, tc.want, err)
		}
	}

	// Prepared plans must still observe inserts and deletes from later transactions.
	finding := model.Finding{
		ID: uuid.NewString(), CampaignID: fixture.campaignIDs[9], Signature: "created after preparation",
		Type: model.FindingServerError, Status: model.FindingUnconfirmed, CreatedAt: time.Now().UTC(),
		Method: "GET", Endpoint: "/new-finding",
	}
	if found, err := fs.ExistsBySignature(ctx, finding.CampaignID, finding.Signature); err != nil || found {
		t.Fatalf("fresh signature already exists: %v", err)
	}
	if err := fs.Create(ctx, finding); err != nil {
		t.Fatal(err)
	}
	if found, err := fs.ExistsBySignature(ctx, finding.CampaignID, finding.Signature); err != nil || !found {
		t.Fatalf("prepared query missed a committed finding: %v", err)
	}
	if _, err := d.DB.ExecContext(ctx, `DELETE FROM findings WHERE id=$1`, finding.ID); err != nil {
		t.Fatal(err)
	}
	if found, err := fs.ExistsBySignature(ctx, finding.CampaignID, finding.Signature); err != nil || found {
		t.Fatalf("prepared query retained a deleted finding: %v", err)
	}
}

// TestLivePreparedReadPoolLifecycle exercises bounded reuse and physical reconnection.
func TestLivePreparedReadPoolLifecycle(t *testing.T) {
	fixture := newFindingReadFixture(t, 200)
	parent := fixture.db
	id := preparedRecordingFixture(t, parent, 1)
	ctx := context.Background()
	logger := zerolog.Nop()

	// A separate owner can close its pool without affecting fixture cleanup or peers.
	d, err := Open(os.Getenv("FFUUZZ_FIX_TEST_DSN"), logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	d.DB.SetMaxOpenConns(2)
	d.DB.SetMaxIdleConns(2)
	fs, rs := d.NewFindingStore(logger), d.NewRecordingStore(logger)
	read := func() error {
		found, err := fs.ExistsBySignature(ctx, fixture.campaignIDs[9], fixture.signature)
		if err != nil || !found {
			return fmt.Errorf("signature result %v: %v", found, err)
		}
		r, err := rs.GetByID(ctx, id, true, 0)
		if err != nil || r == nil || len(r.Entries) != 1 {
			return fmt.Errorf("recording read failed: %v", err)
		}
		return nil
	}
	inspect := func(conn *sqlx.Conn) int {
		t.Helper()
		var pid, count int
		if err := conn.GetContext(ctx, &pid, `SELECT pg_backend_pid()`); err != nil {
			t.Fatal(err)
		}
		if err := conn.GetContext(ctx, &count, `SELECT count(*) FROM pg_prepared_statements WHERE statement=ANY($1)`, pq.Array([]string{findingSignatureQuery, recordingByIDQuery, recordingExchangesQuery})); err != nil {
			t.Fatal(err)
		}
		if count != 3 {
			t.Fatalf("server has %d fixed statements, want 3", count)
		}
		return pid
	}

	// Hold the original connection so the next read must prepare on a new one.
	first, err := d.DB.Connx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = first.Close() })
	firstPID := inspect(first)
	if err := read(); err != nil {
		t.Fatal(err)
	}
	second, err := d.DB.Connx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })
	secondPID := inspect(second)
	if secondPID == firstPID {
		t.Fatal("test did not use a second physical connection")
	}
	_ = second.Close()
	_ = first.Close()

	// Concurrent callers share the fixed set instead of caching IDs or contexts.
	errors := make(chan error, 12)
	var workers sync.WaitGroup
	for i := 0; i < 12; i++ {
		workers.Go(func() {
			for j := 0; j < 20; j++ {
				if err := read(); err != nil {
					errors <- err
					return
				}
			}
		})
	}
	workers.Wait()
	close(errors)
	for err := range errors {
		t.Fatal(err)
	}

	// Evict idle connections; the same stores must work on a fresh backend.
	d.DB.SetMaxIdleConns(0)
	d.DB.SetMaxIdleConns(2)
	if err := read(); err != nil {
		t.Fatal(err)
	}
	fresh, err := d.DB.Connx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = fresh.Close() })
	pid := inspect(fresh)
	if pid == firstPID || pid == secondPID {
		t.Fatal("test did not replace the original backends")
	}
	_ = fresh.Close()

	// Closing one owner invalidates its stores while another owner remains usable.
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := fs.ExistsBySignature(ctx, fixture.campaignIDs[9], fixture.signature); err == nil {
		t.Fatal("closed database's finding store remained usable")
	}
	if _, err := rs.GetByID(ctx, id, true, 0); err == nil {
		t.Fatal("closed database's recording store remained usable")
	}
	if r, err := parent.NewRecordingStore(logger).GetByID(ctx, id, true, 0); err != nil || r == nil {
		t.Fatalf("closing one owner affected another: %v", err)
	}
}

// TestLivePreparedReadCancellation cancels actual blocked PostgreSQL queries.
func TestLivePreparedReadCancellation(t *testing.T) {
	fixture := newFindingReadFixture(t, 200)
	d := fixture.db
	id := preparedRecordingFixture(t, d, 1)
	ctx := context.Background()
	fs, rs := d.NewFindingStore(zerolog.Nop()), d.NewRecordingStore(zerolog.Nop())

	// Separate table locks block signature and entry reads after preparation.
	for _, table := range []string{"findings", "exchanges"} {
		t.Run(table, func(t *testing.T) {
			tx, err := d.DB.BeginTxx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback() }()
			if _, err := tx.ExecContext(ctx, "LOCK TABLE "+table+" IN ACCESS EXCLUSIVE MODE"); err != nil {
				t.Fatal(err)
			}
			requestCtx, cancel := context.WithTimeout(ctx, 75*time.Millisecond)
			defer cancel()
			if table == "findings" {
				_, err = fs.ExistsBySignature(requestCtx, fixture.campaignIDs[9], fixture.signature)
			} else {
				_, err = rs.GetByID(requestCtx, id, true, 1024)
			}
			if err == nil || requestCtx.Err() == nil {
				t.Fatalf("blocked read ignored cancellation: %v", err)
			}
			if err := tx.Rollback(); err != nil {
				t.Fatal(err)
			}

			// Cancellation must not close the shared statement or pin its context.
			if found, err := fs.ExistsBySignature(ctx, fixture.campaignIDs[9], fixture.signature); err != nil || !found {
				t.Fatalf("signature did not recover: %v", err)
			}
			if r, err := rs.GetByID(ctx, id, true, 1024); err != nil || r == nil || len(r.Entries) != 1 {
				t.Fatalf("recording did not recover: %v", err)
			}
		})
	}
}
