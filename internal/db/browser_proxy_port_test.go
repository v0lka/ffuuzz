package db

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

const browserProxyClaimSQL = `(?s)UPDATE browser_capture_sessions s SET proxy_port=\$2.*s.id=\$1.*s.status='starting'.*s.proxy_port IN \(0,\$2\).*NOT EXISTS.*old.proxy_port=-1.*process_exited`

func TestBrowserProxyPortClaimUsesOnlyReservedControlLane(t *testing.T) {
	data, dataMock := newTestDB(t)
	control, controlMock := newTestDB(t)
	store := (&Database{DB: data, control: control}).NewBrowserCaptureStore()
	id := uuid.NewString()
	for range 2 {
		controlMock.ExpectExec(browserProxyClaimSQL).WithArgs(id, 31101).WillReturnResult(sqlmock.NewResult(0, 1))
		if claimed, err := store.ReserveProxyPort(context.Background(), id, 31101); err != nil || !claimed {
			t.Fatal("reservation or same-port retry failed", claimed, err)
		}
	}
	if err := dataMock.ExpectationsWereMet(); err != nil {
		t.Fatal("port claim borrowed evidence capacity", err)
	}
	if err := controlMock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}

func TestBrowserProxyPortOnlyRecognizedUniquenessConflictIsUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name     string
		failure  error
		conflict bool
	}{
		{"owned_port", &pq.Error{Code: "23505", Constraint: "browser_capture_proxy_unconfirmed"}, true},
		{"other_constraint", &pq.Error{Code: "23505", Constraint: "unrelated_identity"}, false},
		{"transport", errors.New("private database failure"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, mock := newTestDB(t)
			mock.ExpectExec(browserProxyClaimSQL).WillReturnError(tc.failure)
			claimed, err := NewBrowserCaptureStore(db).ReserveProxyPort(context.Background(), uuid.NewString(), 31102)
			if claimed || tc.conflict && err != nil || !tc.conflict && !errors.Is(err, tc.failure) {
				t.Fatal("reservation hid an unrelated storage error", claimed, err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestBrowserProxyPortInvalidInputsAndMissingOwnerCannotClaim(t *testing.T) {
	db, mock := newTestDB(t)
	store := NewBrowserCaptureStore(db)
	for _, port := range []int{-1, 0, 65536} {
		if claimed, err := store.ReserveProxyPort(context.Background(), uuid.NewString(), port); err == nil || claimed {
			t.Fatal("invalid proxy port reached SQL", port, claimed, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if claimed, err := store.ReserveProxyPort(ctx, uuid.NewString(), 31103); claimed || !errors.Is(err, context.Canceled) {
		t.Fatal("canceled claim reached storage", claimed, err)
	}
	mock.ExpectExec(browserProxyClaimSQL).WillReturnResult(sqlmock.NewResult(0, 0))
	if claimed, err := store.ReserveProxyPort(context.Background(), uuid.NewString(), 31103); claimed || err != nil {
		t.Fatal("missing/nonstarting owner acquired a port", claimed, err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
