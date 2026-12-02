package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/url"
	"os"
	"testing"
	"time"

	"ffuuzz/internal/db"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"
)

// Exercise the actual command parser and database adapter in a disposable schema.
func TestStorageReleaseFailedStartsAcceptance(t *testing.T) {
	dsn := os.Getenv("FFUUZZ_FIX_TEST_DSN")
	if dsn == "" {
		if os.Getenv("FFUUZZ_REQUIRE_DB_TESTS") == "1" {
			t.Fatal("dedicated acceptance database required")
		}
		t.Skip("disposable local acceptance DB required")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ffuuzz_fixes_acceptance" {
		t.Fatal("dedicated local acceptance database required")
	}
	admin, err := sqlx.Connect("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Close() })
	schema := "release_cli_" + uuid.NewString()[:8]
	if _, err := admin.Exec(`CREATE SCHEMA ` + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = admin.Exec(`DROP SCHEMA ` + schema + ` CASCADE`) })
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	d, err := db.Open(u.String(), zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close() })
	ctx := context.Background()
	old := time.Now().Add(-72 * time.Hour)
	id := uuid.NewString()
	o := operations.Operation{ID: id, RunID: id, Kind: "start_campaign", KeyHash: uuid.NewString(), Fingerprint: "fixture", ResourceID: uuid.NewString(), Status: "QUEUED", CreatedAt: old, UpdatedAt: old}
	ledger := db.NewOperationStore(d.DB)
	if _, _, err := ledger.Claim(ctx, o); err != nil {
		t.Fatal(err)
	}
	o.Status = "FAILED"
	if err := ledger.Update(ctx, o); err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	t.Setenv("FFUUZZ_DATABASE_URI", u.String())
	cutoff := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339)
	for _, test := range []struct {
		apply    bool
		eligible int64
		released int64
	}{{false, 1, 0}, {true, 1, 1}, {true, 0, 0}} {
		args := []string{"-release-failed-starts-before", cutoff}
		if test.apply {
			args = append(args, "-apply")
		}
		var out, diagnostic bytes.Buffer
		if code := New(&out, &diagnostic).runStorage(args); code != 0 {
			t.Fatal("storage command failed", code, diagnostic.String())
		}
		var result struct {
			Reservations db.StartReservationRelease `json:"start_reservations"`
			Offline      bool                       `json:"offline_required"`
			StopRetained bool                       `json:"stop_receipts_retained"`
			KeysRetained bool                       `json:"idempotency_keys_retained"`
		}
		if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.Reservations.Applied != test.apply || result.Reservations.Eligible != test.eligible || result.Reservations.Released != test.released || !result.Offline || !result.StopRetained || !result.KeysRetained {
			t.Fatal("incorrect maintenance output", out.String(), err)
		}
	}
}
