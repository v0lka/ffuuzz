package db

import (
	"context"
	"errors"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

func TestPrepareRunNormalizesStorageErrors(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		code string
	}{
		{"quota", &pq.Error{Code: "53100", Message: "FFUUZZ_STORAGE_LIMIT"}, "STORAGE_LIMIT"},
		{"physical storage failure", &pq.Error{Code: "53100", Message: "PRIVATE_DISK_DETAIL"}, "OPERATION_FAILED"},
		{"canceled", context.Canceled, "CANCELED"},
		{"deadline", context.DeadlineExceeded, "TIMEOUT"},
		{"other SQL error", &pq.Error{Code: "23503"}, "OPERATION_FAILED"},
	} {
		t.Run(test.name, func(t *testing.T) {
			database, mock := newTestDB(t)
			digest := strings.Repeat("a", 64)
			mock.ExpectExec("UPDATE campaign_runs SET corpus_sha256").
				WithArgs(digest, "run").WillReturnError(test.err)
			err := NewCampaignStore(database, zerolog.Nop()).PrepareRun(context.Background(), "run", digest)
			if !errors.Is(err, test.err) {
				t.Fatalf("private cause lost: %v", err)
			}
			if got := operations.PublicError(err).Code; got != test.code {
				t.Fatalf("public code = %s, want %s", got, test.code)
			}
			if errors.Is(err, model.ErrStorageLimit) != (test.code == "STORAGE_LIMIT") {
				t.Fatalf("incorrect storage category: %v", err)
			}
			if err := mock.ExpectationsWereMet(); err != nil {
				t.Fatal(err)
			}
		})
	}
}
