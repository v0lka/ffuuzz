package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"testing"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
)

// TestPreparedReadsPartialFailure releases every successful earlier preparation.
func TestPreparedReadsPartialFailure(t *testing.T) {
	queries := []string{findingSignatureQuery, recordingByIDQuery, recordingExchangesQuery}
	for failed := range queries {
		t.Run(fmt.Sprint(failed), func(t *testing.T) {
			database, mock := newTestDB(t)
			failure := errors.New("preparation failed")
			for i := 0; i <= failed; i++ {
				expectation := mock.ExpectPrepare(regexp.QuoteMeta(queries[i]))
				if i == failed {
					expectation.WillReturnError(failure)
				} else {
					expectation.WillBeClosed()
				}
			}
			reads, err := newPreparedReads(context.Background(), database)
			if reads != nil || !errors.Is(err, failure) {
				t.Fatalf("partial set published or original error lost: %v %v", reads, err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// TestPreparedReadsPreparationCancellation bounds startup work and cleans partial state.
func TestPreparedReadsPreparationCancellation(t *testing.T) {
	database, mock := newTestDB(t)
	mock.ExpectPrepare(regexp.QuoteMeta(findingSignatureQuery)).WillBeClosed()
	mock.ExpectPrepare(regexp.QuoteMeta(recordingByIDQuery)).WillDelayFor(5 * time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	reads, err := newPreparedReads(ctx, database)
	if reads != nil || err == nil || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("preparation ignored cancellation: %v %v", reads, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestPreparedReadsSharedLifecycle proves factories reuse statements and close the pool.
func TestPreparedReadsSharedLifecycle(t *testing.T) {
	database, mock := newTestDB(t)
	for _, query := range []string{findingSignatureQuery, recordingByIDQuery, recordingExchangesQuery} {
		mock.ExpectPrepare(regexp.QuoteMeta(query)).WillBeClosed()
	}
	reads, err := newPreparedReads(context.Background(), database)
	if err != nil {
		t.Fatal(err)
	}
	d := &Database{DB: database, reads: reads}
	logger := zerolog.Nop()

	// Different stores and IDs must not create extra logical statements.
	for i := 0; i < 20; i++ {
		mock.ExpectQuery(regexp.QuoteMeta(findingSignatureQuery)).WithArgs("campaign", fmt.Sprint(i)).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
		found, err := d.NewFindingStore(logger).ExistsBySignature(context.Background(), "campaign", fmt.Sprint(i))
		if err != nil || !found {
			t.Fatalf("shared lookup failed: %v %v", found, err)
		}
	}
	mock.ExpectQuery(regexp.QuoteMeta(recordingByIDQuery)).WithArgs("absent").WillReturnError(sql.ErrNoRows)
	if recording, err := d.NewRecordingStore(logger).GetByID(context.Background(), "absent", true, 0); err != nil || recording != nil {
		t.Fatalf("missing recording semantics changed: %v %v", recording, err)
	}

	// A pool close error must be preserved after all prepared statements are closed.
	failure := errors.New("pool close failed")
	mock.ExpectClose().WillReturnError(failure)
	if err := d.Close(); !errors.Is(err, failure) {
		t.Fatalf("pool close error lost: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatalf("repeated close failed: %v", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

// TestPreparedReadCancellationDoesNotPoisonReuse separates caller context from lifetime.
func TestPreparedReadCancellationDoesNotPoisonReuse(t *testing.T) {
	database, mock := newTestDB(t)
	for _, query := range []string{findingSignatureQuery, recordingByIDQuery, recordingExchangesQuery} {
		mock.ExpectPrepare(regexp.QuoteMeta(query)).WillBeClosed()
	}
	reads, err := newPreparedReads(context.Background(), database)
	if err != nil {
		t.Fatal(err)
	}
	store := (&Database{DB: database, reads: reads}).NewFindingStore(zerolog.Nop())

	// Cancel one in-flight read, then use the same shared statement successfully.
	mock.ExpectQuery(regexp.QuoteMeta(findingSignatureQuery)).WithArgs("campaign", "slow").WillDelayFor(5 * time.Second).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, err := store.ExistsBySignature(ctx, "campaign", "slow"); err == nil || ctx.Err() == nil {
		t.Fatalf("read ignored cancellation: %v", err)
	}
	mock.ExpectQuery(regexp.QuoteMeta(findingSignatureQuery)).WithArgs("campaign", "next").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(false))
	if found, err := store.ExistsBySignature(context.Background(), "campaign", "next"); err != nil || found {
		t.Fatalf("cancelled read poisoned the next caller: %v %v", found, err)
	}
	if err := reads.close(); err != nil {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
