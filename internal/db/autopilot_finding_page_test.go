package db

import (
	"context"
	"errors"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
)

// Shared admission must not merge live-detail reads with retained report history.
func TestRunFindingReadersKeepAdmissionAndMembershipSeparate(t *testing.T) {
	const campaign = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	const run = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	for _, report := range []bool{false, true} {
		for _, state := range []string{"invalid", "missing", "present"} {
			t.Run(map[bool]string{false: "live/", true: "report/"}[report]+state, func(t *testing.T) {
				database, mock := newTestDB(t)
				store := NewCampaignStore(database, zerolog.Nop())
				read := store.RunFindingRefs
				if report {
					read = store.ReportRunFindingRefs
				}
				limit := 1
				if state == "invalid" {
					limit = 0
				} else {
					mock.ExpectQuery("SELECT EXISTS").WithArgs(campaign, run).WillReturnRows(sqlmock.NewRows([]string{"exists"}).AddRow(state == "present"))
				}
				if state == "present" {
					query := "SELECT o.finding_id FROM finding_occurrences o JOIN findings"
					if report {
						query = "SELECT finding_id FROM finding_occurrences"
					}
					mock.ExpectQuery(query).WithArgs(campaign, run, limit, 0).WillReturnRows(sqlmock.NewRows([]string{"finding_id"}).AddRow(campaign))
				}
				rows, err := read(context.Background(), campaign, run, limit, 0)
				switch state {
				case "invalid":
					if !errors.Is(err, contract.ErrInvalid) {
						t.Fatal(err)
					}
				case "missing":
					if !errors.Is(err, contract.ErrNotFound) {
						t.Fatal(err)
					}
				case "present":
					if err != nil || len(rows) != 1 || rows[0] != campaign {
						t.Fatal(rows, err)
					}
				}
				if err := mock.ExpectationsWereMet(); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}
