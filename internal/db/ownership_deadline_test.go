package db

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestOwnershipProbeOwnsOneBoundedDeadline(t *testing.T) {
	for _, tc := range []struct {
		name  string
		delay time.Duration
		lost  bool
	}{
		{"slow_healthy", 1500 * time.Millisecond, false},
		{"unconfirmed", ownershipProbeTimeout + time.Second, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				pool, mock := newTestDB(t)
				defer func() { _ = pool.Close() }()
				owner, err := pool.Connx(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = owner.Close() }()
				d := &Database{DB: pool, owner: owner, generation: 7}
				mock.ExpectQuery("SELECT EXISTS.*pg_locks").WithArgs(int64(7)).WillDelayFor(tc.delay).WillReturnRows(sqlmock.NewRows([]string{"valid"}).AddRow(true))
				start := time.Now()
				err = d.CheckOwnership(context.Background())
				if (err != nil) != tc.lost || tc.lost && !errors.Is(err, ErrRuntimeOwnershipLost) {
					t.Fatal("incorrect ownership result", err)
				}
				if time.Since(start) != min(tc.delay, ownershipProbeTimeout) {
					t.Fatal("ownership probe ignored its deadline", time.Since(start))
				}
				if err := mock.ExpectationsWereMet(); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}
