package autopilot

import (
	"context"
	"encoding/json"
	"net/url"
	"os"
	"strconv"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/db"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"
)

// Exercise the real SQL adapter and Workspace projection together. SQL returns
// the ledger and document in one row, including legacy/absent ledger versions.
func TestWorkspaceBudgetRevisionFromSQLRead(t *testing.T) {
	for _, ledger := range []struct {
		name, raw        string
		revision, tokens int64
	}{
		{"absent", `{}`, 0, 0},
		{"legacy", `{"input_tokens":100}`, 0, 100},
		{"reserved", `{"revision":1,"input_tokens":100}`, 1, 100},
		{"settled", `{"revision":2,"input_tokens":12}`, 2, 12},
	} {
		t.Run(ledger.name, func(t *testing.T) {
			database, mock, err := sqlmock.New()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = database.Close() }()
			service, err := New(db.NewAutopilotStore(sqlx.NewDb(database, "sqlmock")), func(context.Context) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = service.Close(context.Background()) }()
			id := uuid.NewString()
			document, _ := json.Marshal(contract.Document{Task: contract.Task{ID: id, State: contract.Planning, Revision: 7, Usage: contract.Usage{InputTokens: 999, ChildLaunches: 3, Replans: 1}}, LastSeq: 9})
			workspace := &Workspace{service: service}
			for _, observe := range []bool{false, true} {
				mock.ExpectQuery("SELECT t.document,c.cancel_requested,COALESCE").WithArgs(id).WillReturnRows(sqlmock.NewRows([]string{"document", "cancel_requested", "budget"}).AddRow(document, false, []byte(ledger.raw)))
				var snapshot *contract.AutopilotSnapshot
				if observe {
					observation, e := workspace.Observe(context.Background(), id, 9)
					if e != nil {
						t.Fatal(e)
					}
					snapshot = &observation.Snapshot
				} else {
					snapshot, err = workspace.Get(context.Background(), id)
					if err != nil {
						t.Fatal(err)
					}
				}
				if snapshot.BudgetRevision != ledger.revision || snapshot.Task.Usage.InputTokens != ledger.tokens || snapshot.Task.Revision != 7 || snapshot.Watermark != 9 || snapshot.Task.Usage.ChildLaunches != 3 || snapshot.Task.Usage.Replans != 1 {
					t.Fatalf("inconsistent independent projections: %+v", snapshot)
				}
				wire, err := json.Marshal(snapshot)
				if err != nil {
					t.Fatal(err)
				}
				var public map[string]json.RawMessage
				if err = json.Unmarshal(wire, &public); err != nil || string(public["budget_revision"]) != strconv.FormatInt(ledger.revision, 10) {
					t.Fatal("missing public budget revision", string(wire), err)
				}
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Opt-in acceptance against the dedicated disposable database. No model,
// Planner or target execution is constructed or dispatched by these reads.
func TestLiveWorkspaceBudgetRevisionFromDatabase(t *testing.T) {
	dsn := os.Getenv("FFUUZZ_FIX_TEST_DSN")
	if dsn == "" {
		if os.Getenv("FFUUZZ_REQUIRE_DB_TESTS") == "1" {
			t.Fatal("FFUUZZ_FIX_TEST_DSN is required")
		}
		t.Skip("disposable local acceptance DB required")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ffuuzz_fixes_acceptance" {
		t.Fatal("dedicated local acceptance database required")
	}
	database, err := db.Open(dsn, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = database.Close() }()
	store := database.NewAutopilotStore()
	service, err := New(store, func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = service.Close(context.Background()) }()
	ctx := context.Background()
	receipt, err := service.Create(ctx, CreateRequest{Key: uuid.NewString(), Goal: "Observe independent budget versions", BackendID: "local"})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := database.DB.Exec(`DELETE FROM autopilot_tasks WHERE id=$1`, receipt.TaskID); err != nil {
			t.Error(err)
		}
	}()
	workspace := &Workspace{service: service}
	check := func(revision, input, output int64) {
		t.Helper()
		observation, err := workspace.Observe(ctx, receipt.TaskID, receipt.Seq)
		if err != nil {
			t.Fatal(err)
		}
		snapshot := observation.Snapshot
		if snapshot.BudgetRevision != revision || snapshot.Task.Usage.InputTokens != input || snapshot.Task.Usage.OutputTokens != output || snapshot.Task.Revision != receipt.Revision || snapshot.Watermark != receipt.Seq || len(observation.Events) != 0 {
			t.Fatalf("database-to-Workspace version mismatch: %+v", observation)
		}
	}
	check(0, 0, 0)
	request := contract.BudgetRequest{ID: uuid.NewString(), TaskID: receipt.TaskID, TaskRevision: receipt.Revision, Epoch: service.Epoch(), Kind: "model", BackendID: "local", InputTokens: 100, OutputTokens: 128}
	permit, err := store.ReserveBudget(ctx, request)
	if err != nil {
		t.Fatal(err)
	}
	check(1, 100, 128)
	settlement := contract.BudgetSettlement{ID: permit.ID, TaskID: permit.TaskID, Epoch: permit.Epoch, Attempted: true, InputTokens: 12, OutputTokens: 4}
	if _, err := store.SettleBudget(ctx, settlement); err != nil {
		t.Fatal(err)
	}
	check(2, 12, 4)
	if retry, err := store.ReserveBudget(ctx, request); err != nil || retry.Fresh {
		t.Fatal("reservation retry", retry, err)
	}
	if _, err := store.SettleBudget(ctx, settlement); err != nil {
		t.Fatal(err)
	}
	check(2, 12, 4)
}
