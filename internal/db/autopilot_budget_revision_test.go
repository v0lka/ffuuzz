package db

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/jmoiron/sqlx"
)

func TestAutopilotBudgetStateWriteAdvancesOnlyLedgerRevision(t *testing.T) {
	for _, revision := range []int64{0, 41, math.MaxInt64 - 1} {
		t.Run(strconv.FormatInt(revision, 10), func(t *testing.T) {
			database, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = database.Close() }()
			mock.ExpectBegin()
			tx, err := sqlx.NewDb(database, "sqlmock").Beginx()
			if err != nil {
				t.Fatal(err)
			}
			state := autopilotBudgetState{Revision: revision, ModelCalls: 1, InputTokens: 12, OutputTokens: 4}
			expected := state
			expected.Revision++
			raw, _ := json.Marshal(expected)
			mock.ExpectExec("INSERT INTO autopilot_budget_state").WithArgs("task", raw).WillReturnResult(sqlmock.NewResult(0, 1))
			mock.ExpectCommit()
			if err := writeBudgetState(context.Background(), tx, "task", state); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestAutopilotBudgetRevisionCannotWrapOrWriteRepeatedExhaustion(t *testing.T) {
	for _, exhausted := range []bool{false, true} {
		database, mock, err := sqlmock.New()
		if err != nil {
			t.Fatal(err)
		}
		mock.ExpectBegin()
		tx, err := sqlx.NewDb(database, "sqlmock").Beginx()
		if err != nil {
			t.Fatal(err)
		}
		mock.ExpectRollback()
		if exhausted {
			_, err = haltAutopilotBudget(context.Background(), tx, "task", autopilotBudgetState{Exhausted: true})
			if !errors.Is(err, contract.ErrBudget) {
				t.Fatal(err)
			}
		} else if err := writeBudgetState(context.Background(), tx, "task", autopilotBudgetState{Revision: math.MaxInt64}); !errors.Is(err, contract.ErrLimit) {
			t.Fatal("revision wrapped", err)
		}
		_ = tx.Rollback()
		if err := mock.ExpectationsWereMet(); err != nil {
			t.Fatal(err)
		}
		_ = database.Close()
	}
}
