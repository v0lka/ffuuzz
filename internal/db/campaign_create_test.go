package db

import (
	"context"
	"errors"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/DATA-DOG/go-sqlmock"
	"github.com/rs/zerolog"
)

func TestCampaignCreationTransactionBoundaries(t *testing.T) {
	failure := errors.New("database failure")
	for _, filtered := range []bool{false, true} {
		for _, stage := range []string{"success", "insert", "links", "commit", "empty"} {
			if !filtered && stage == "empty" {
				continue
			}
			name := stage + "/explicit"
			if filtered {
				name = stage + "/filter"
			}
			t.Run(name, func(t *testing.T) {
				d, mock := newTestDB(t)
				defer func() { _ = d.Close() }()
				store := NewCampaignStore(d, zerolog.Nop())
				c := model.Campaign{ID: "campaign", Name: "kept", Status: model.CampaignCreated, CreatedAt: time.Now(), UpdatedAt: time.Now(), RecordingIDs: []string{"first", "second"}}
				mock.ExpectBegin()
				insert := mock.ExpectExec("INSERT INTO campaigns").WithArgs(c.ID, c.Name, string(c.Status), c.CreatedAt, c.UpdatedAt, sqlmock.AnyArg())
				if stage == "insert" {
					insert.WillReturnError(failure)
					mock.ExpectRollback()
				} else {
					insert.WillReturnResult(sqlmock.NewResult(0, 1))
					if filtered {
						links := mock.ExpectExec("INSERT INTO campaign_recordings").WithArgs(c.ID, "https", "::1", 8443, `/a\_\%%`)
						switch stage {
						case "links":
							links.WillReturnError(failure)
						case "empty":
							links.WillReturnResult(sqlmock.NewResult(0, 0))
						default:
							links.WillReturnResult(sqlmock.NewResult(0, 3))
						}
					} else {
						mock.ExpectExec("INSERT INTO campaign_recordings").WithArgs(c.ID, "first").WillReturnResult(sqlmock.NewResult(0, 1))
						links := mock.ExpectExec("INSERT INTO campaign_recordings").WithArgs(c.ID, "second")
						if stage == "links" {
							links.WillReturnError(failure)
						} else {
							links.WillReturnResult(sqlmock.NewResult(0, 1))
						}
					}
					switch stage {
					case "links", "empty":
						mock.ExpectRollback()
					case "commit":
						mock.ExpectCommit().WillReturnError(failure)
					default:
						mock.ExpectCommit()
					}
				}
				var err error
				if filtered {
					var n int
					n, err = store.CreateWithFilter(context.Background(), c, "https", "::1", 8443, `/a_%`)
					if stage == "success" && n != 3 {
						t.Fatal(n)
					}
				} else {
					err = store.Create(context.Background(), c)
				}
				switch stage {
				case "success":
					if err != nil {
						t.Fatal(err)
					}
				case "empty":
					if !errors.Is(err, model.ErrNoMatchingRecordings) {
						t.Fatal(err)
					}
				default:
					if !errors.Is(err, failure) {
						t.Fatal(err)
					}
				}
				if err := mock.ExpectationsWereMet(); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}
