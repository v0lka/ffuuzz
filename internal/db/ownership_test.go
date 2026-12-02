package db

import (
	"context"
	"errors"
	"github.com/DATA-DOG/go-sqlmock"
	"testing"
	"time"
)

// Probe the retained session and distinguish a lost lock from a healthy pool.
func TestCheckOwnershipRejectsMissingLockAndSessionFailure(t *testing.T) {
	for _, tc := range []struct {
		name    string
		valid   bool
		failure error
	}{
		{"owned", true, nil}, {"unlocked", false, nil}, {"disconnected", false, errors.New("driver private detail")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, mock := newTestDB(t)
			defer func() { _ = pool.Close() }()
			owner, err := pool.Connx(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = owner.Close() }()
			d := &Database{DB: pool, owner: owner, generation: 7}
			query := mock.ExpectQuery("SELECT EXISTS.*pg_locks").WithArgs(int64(7))
			if tc.failure != nil {
				query.WillReturnError(tc.failure)
			} else {
				query.WillReturnRows(sqlmock.NewRows([]string{"valid"}).AddRow(tc.valid))
			}
			err = d.CheckOwnership(context.Background())
			if tc.valid && err != nil || !tc.valid && !errors.Is(err, ErrRuntimeOwnershipLost) {
				t.Fatal(err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
	if err := (&Database{generation: 7}).CheckOwnership(context.Background()); !errors.Is(err, ErrRuntimeOwnershipLost) {
		t.Fatal(err)
	}
}

// Concurrent observers share SQL, and a short observer deadline cannot cancel it.
func TestOwnershipProbeCoalescesIndependentObservers(t *testing.T) {
	pool, mock := newTestDB(t)
	owner, err := pool.Connx(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := owner.Close(); err != nil {
			t.Error(err)
		}
	}()
	d := &Database{DB: pool, owner: owner, generation: 7}
	mock.ExpectQuery("SELECT EXISTS.*pg_locks").WithArgs(int64(7)).WillDelayFor(80 * time.Millisecond).WillReturnRows(sqlmock.NewRows([]string{"valid"}).AddRow(true))
	short, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := d.CheckOwnership(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if err := d.CheckOwnership(context.Background()); err != nil {
		t.Fatal("observer canceled shared probe", err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
