package db

import (
	"context"
	"errors"
	"testing"

	"github.com/DATA-DOG/go-sqlmock"
)

func TestRuntimeActivityDoesNotTurnReadFailureIntoIdle(t *testing.T) {
	for _, test := range []struct {
		active bool
		err    error
	}{
		{active: true}, {active: false}, {err: errors.New("database unavailable")},
	} {
		sql, mock := newTestDB(t)
		query := mock.ExpectQuery("SELECT[[:space:]]+EXISTS")
		if test.err != nil {
			query.WillReturnError(test.err)
		} else {
			query.WillReturnRows(sqlmock.NewRows([]string{"active"}).AddRow(test.active))
		}
		database := &Database{DB: sql}
		active, err := database.HasActiveWork(context.Background())
		if test.err != nil && err == nil {
			t.Fatal("database failure presented as idle")
		}
		if test.err == nil && (err != nil || active != test.active) {
			t.Fatal("activity projection changed", active, err)
		}
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
	}
}
