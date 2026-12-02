package db

import (
	"context"
	"testing"

	"ffuuzz/internal/model"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
)

func TestArtifactFailureCannotDowngradeReadyReceipt(t *testing.T) {
	for _, ready := range []bool{true, false} {
		t.Run(map[bool]string{true: "ready", false: "missing"}[ready], func(t *testing.T) {
			db, mock := newTestDB(t)
			store := NewArtifactStore(db, zerolog.Nop())
			mock.ExpectExec(`UPDATE artifacts SET .* AND \(state<>'READY' OR \$2='READY'\)`).WithArgs("finding", "FAILED", "WRITE_FAILED", int64(0), "").WillReturnResult(sqlmock.NewResult(0, 0))
			mock.ExpectQuery("SELECT EXISTS").WithArgs("finding").WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(ready))
			err := store.SetPublication(context.Background(), model.Artifact{FindingID: "finding", State: "FAILED", ErrorCode: "WRITE_FAILED"})
			if (err == nil) != ready {
				t.Fatal("ready receipt must survive; missing receipt must fail", err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
