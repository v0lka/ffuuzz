package db

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
)

// Metadata reads must distinguish unavailable receipts from genuinely missing ones.
func TestFindingArtifactReadErrorsRemainVisible(t *testing.T) {
	for _, list := range []bool{false, true} {
		name := "detail"
		if list {
			name = "list"
		}
		t.Run(name, func(t *testing.T) {
			sql, mock := newTestDB(t)
			s := NewFindingStore(sql, zerolog.Nop())
			mock.ExpectQuery("SELECT.*").WillReturnRows(sqlmock.NewRows([]string{"id", "campaign_id"}).AddRow("finding", "campaign"))
			broken := errors.New("receipt lookup unavailable")
			mock.ExpectQuery("SELECT.*").WillReturnError(broken)
			var err error
			if list {
				rows, readErr := s.ListAll(context.Background(), "", "", "", nil, 50, 0)
				err = readErr
				if rows != nil {
					t.Error("returned partial rows after receipt failure")
				}
			} else {
				row, readErr := s.GetByID(context.Background(), "finding")
				err = readErr
				if row != nil {
					t.Error("returned partial detail after receipt failure")
				}
			}
			if !errors.Is(err, broken) {
				t.Fatal("receipt failure was hidden", err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
