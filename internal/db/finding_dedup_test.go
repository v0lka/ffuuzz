package db

import (
	"context"
	"errors"
	"ffuuzz/internal/model"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
	"testing"
)

func TestFindingCreateRejectsExistingSignature(t *testing.T) {
	db, mock := newTestDB(t)
	mock.ExpectBegin()
	mock.ExpectExec("SELECT pg_advisory_xact_lock").WithArgs("campaign:signature").WillReturnResult(sqlmock.NewResult(0, 1))
	mock.ExpectQuery("SELECT EXISTS").WithArgs("campaign", "signature").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(true))
	mock.ExpectRollback()
	err := NewFindingStore(db, zerolog.Nop()).Create(context.Background(), model.Finding{CampaignID: "campaign", Signature: "signature"})
	if !errors.Is(err, model.ErrDuplicateFinding) {
		t.Fatal(err)
	}
	if err := mock.ExpectationsWereMet(); err != nil {
		t.Fatal(err)
	}
}
