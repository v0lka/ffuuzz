package db

import (
	"context"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/jmoiron/sqlx"
)

func browserPortSession() model.BrowserCaptureSession {
	session := browserCaptureFixture()
	session.Status, session.StartedAt = "starting", nil
	return session
}

func requireBrowserPortClaim(t *testing.T, store *BrowserCaptureStore, id string, port int, want bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if got, err := store.ReserveProxyPort(ctx, id, port); err != nil || got != want {
		t.Fatal("unexpected proxy-port reservation", id, port, got, want, err)
	}
}

func TestLiveBrowserProxyPortQuarantineSurvivesRecoveryAndNewStore(t *testing.T) {
	f := browserCaptureDatabase(t)
	store, ctx := f.db.NewBrowserCaptureStore(), context.Background()
	old := browserPortSession()
	if _, _, err := store.Create(ctx, old); err != nil {
		t.Fatal(err)
	}
	before := browserCaptureQuota(t, f.admin)
	for range 2 {
		requireBrowserPortClaim(t, store, old.ID, 31111, true)
	}
	requireBrowserPortClaim(t, store, old.ID, 31113, false)
	if after := browserCaptureQuota(t, f.admin); after != before {
		t.Fatal("port retry charged the prepaid control row", before, after)
	}
	started := time.Now().UTC()
	old.Status, old.StartedAt = "running", &started
	if err := store.Update(ctx, old.ID, old.BrowserCaptureProgress); err != nil {
		t.Fatal(err)
	}
	requireBrowserPortClaim(t, store, old.ID, 31111, false)
	if err := store.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	var port int
	if err := f.admin.Get(&port, `SELECT proxy_port FROM browser_capture_sessions WHERE id=$1`, old.ID); err != nil || port != 31111 {
		t.Fatal("recovery discarded the old browser socket identity", port, err)
	}
	reopened, err := sqlx.Connect("postgres", f.dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = reopened.Close() }()
	restarted := NewBrowserCaptureStore(reopened)
	fresh := browserPortSession()
	if _, _, err := restarted.Create(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	requireBrowserPortClaim(t, restarted, fresh.ID, 31111, false)
	requireBrowserPortClaim(t, restarted, fresh.ID, 31112, true)
	requireBrowserPortClaim(t, restarted, old.ID, 31113, false)
	for _, replacement := range []int{-1, 0, 31113} {
		if _, err := f.admin.Exec(`UPDATE browser_capture_sessions SET proxy_port=$2 WHERE id=$1`, old.ID, replacement); err == nil {
			t.Fatal("SQL reassigned an accepted proxy identity", replacement)
		}
	}
	requireBrowserPortClaim(t, restarted, browserPortSession().ID, 31114, false)
	browserCaptureQuota(t, f.admin)
}

func TestLiveBrowserProxyPortConfirmedExitReleasesPortWithoutReassigningHistory(t *testing.T) {
	f := browserCaptureDatabase(t)
	store, ctx := f.db.NewBrowserCaptureStore(), context.Background()
	old, fresh := browserPortSession(), browserPortSession()
	for _, session := range []model.BrowserCaptureSession{old, fresh} {
		if _, _, err := store.Create(ctx, session); err != nil {
			t.Fatal(err)
		}
	}
	before := browserCaptureQuota(t, f.admin)
	requireBrowserPortClaim(t, store, old.ID, 31121, true)
	requireBrowserPortClaim(t, store, fresh.ID, 31121, false)
	ended := time.Now().UTC()
	old.Status, old.CompletedAt, old.ProcessExited = "completed", &ended, true
	if err := store.Update(ctx, old.ID, old.BrowserCaptureProgress); err != nil {
		t.Fatal(err)
	}
	requireBrowserPortClaim(t, store, fresh.ID, 31121, true)
	if _, err := f.admin.Exec(`UPDATE browser_capture_sessions SET proxy_port=31122 WHERE id=$1`, old.ID); err == nil {
		t.Fatal("confirmed exit permitted historical port reassignment")
	}
	var port int
	if err := f.admin.Get(&port, `SELECT proxy_port FROM browser_capture_sessions WHERE id=$1`, old.ID); err != nil || port != 31121 {
		t.Fatal("released ownership erased historical port identity", port, err)
	}
	if after := browserCaptureQuota(t, f.admin); after != before {
		t.Fatal("port transfer changed prepaid accounting", before, after)
	}
}

func TestLiveBrowserProxyPortConcurrentClaimsHaveOneOwner(t *testing.T) {
	f := browserCaptureDatabase(t)
	store, ctx := NewBrowserCaptureStore(f.admin), context.Background()
	a, b := browserPortSession(), browserPortSession()
	for _, session := range []model.BrowserCaptureSession{a, b} {
		if _, _, err := store.Create(ctx, session); err != nil {
			t.Fatal(err)
		}
	}
	before := browserCaptureQuota(t, f.admin)
	start := make(chan struct{})
	type result struct {
		id      string
		claimed bool
		err     error
	}
	results := make(chan result, 2)
	for _, id := range []string{a.ID, b.ID} {
		go func() {
			<-start
			bounded, cancel := context.WithTimeout(ctx, 2*time.Second)
			defer cancel()
			claimed, err := store.ReserveProxyPort(bounded, id, 31131)
			results <- result{id, claimed, err}
		}()
	}
	close(start)
	winner := ""
	var failure error
	var duplicate bool
	for range 2 {
		got := <-results
		if got.err != nil {
			failure = got.err
		}
		if got.claimed {
			if winner != "" {
				duplicate = true
			}
			winner = got.id
		}
	}
	if failure != nil {
		t.Fatal(failure)
	}
	if duplicate {
		t.Fatal("two sessions claimed the same live proxy port")
	}
	if winner == "" {
		t.Fatal("neither starting session claimed an unused proxy port")
	}
	var count int
	if err := f.admin.Get(&count, `SELECT count(*) FROM browser_capture_sessions WHERE proxy_port=31131 AND progress->'process_exited' IS DISTINCT FROM 'true'::jsonb`); err != nil || count != 1 {
		t.Fatal("port ownership was not durable and unique", count, err)
	}
	if after := browserCaptureQuota(t, f.admin); after != before {
		t.Fatal("concurrent reservation changed quota", before, after)
	}
}

func TestLiveBrowserProxyPortLegacyUnknownSocketFailsClosed(t *testing.T) {
	f := browserCaptureDatabase(t)
	store, ctx := f.db.NewBrowserCaptureStore(), context.Background()
	for _, tc := range []struct {
		name, status                                            string
		port                                                    int
		started, exited, omitExit, nullStart, nullExit, blocked bool
	}{
		{"new_prelaunch", "starting", 0, false, false, false, false, false, false},
		{"legacy_unstarted", "starting", -1, false, false, false, false, false, true},
		{"legacy_started_at_null", "interrupted", -1, false, false, false, true, false, true},
		{"legacy_running", "running", -1, true, false, false, false, false, true},
		{"legacy_interrupted", "interrupted", -1, true, false, false, false, false, true},
		{"legacy_failed_missing_exit", "failed", -1, true, false, true, false, false, true},
		{"legacy_failed_null_exit", "failed", -1, true, false, false, false, true, true},
		{"legacy_confirmed_exit", "completed", -1, true, true, false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			legacy, fresh := browserPortSession(), browserPortSession()
			legacy.Status, legacy.ProcessExited = tc.status, tc.exited
			if tc.started {
				now := time.Now().UTC()
				legacy.StartedAt = &now
			}
			for _, session := range []model.BrowserCaptureSession{legacy, fresh} {
				if _, _, err := store.Create(ctx, session); err != nil {
					t.Fatal(err)
				}
			}
			defer func() {
				if _, err := f.admin.Exec(`DELETE FROM browser_capture_sessions WHERE id IN ($1,$2)`, legacy.ID, fresh.ID); err != nil {
					t.Error(err)
				}
			}()
			if _, err := f.admin.Exec(`UPDATE browser_capture_sessions SET proxy_port=$2 WHERE id=$1`, legacy.ID, tc.port); err != nil {
				t.Fatal(err)
			}
			if tc.omitExit {
				if _, err := f.admin.Exec(`UPDATE browser_capture_sessions SET progress=progress-'process_exited' WHERE id=$1`, legacy.ID); err != nil {
					t.Fatal(err)
				}
			}
			if tc.nullStart {
				if _, err := f.admin.Exec(`UPDATE browser_capture_sessions SET progress=progress||'{"started_at":null}'::jsonb WHERE id=$1`, legacy.ID); err != nil {
					t.Fatal(err)
				}
			}
			if tc.nullExit {
				if _, err := f.admin.Exec(`UPDATE browser_capture_sessions SET progress=progress||'{"process_exited":null}'::jsonb WHERE id=$1`, legacy.ID); err != nil {
					t.Fatal(err)
				}
			}
			requireBrowserPortClaim(t, store, fresh.ID, 31141, !tc.blocked)
			if tc.blocked {
				if _, err := f.admin.Exec(`UPDATE browser_capture_sessions SET progress=progress||'{"process_exited":true}'::jsonb WHERE id=$1`, legacy.ID); err != nil {
					t.Fatal(err)
				}
				requireBrowserPortClaim(t, store, fresh.ID, 31141, true)
			}
			browserCaptureQuota(t, f.admin)
		})
	}
}

func TestLiveBrowserProxyPortReservationAndStopRemainPrepaidAtFullLockedQuota(t *testing.T) {
	f := browserCaptureDatabase(t)
	store, ctx := f.db.NewBrowserCaptureStore(), context.Background()
	a, b := browserPortSession(), browserPortSession()
	for _, session := range []model.BrowserCaptureSession{a, b} {
		if _, _, err := store.Create(ctx, session); err != nil {
			t.Fatal(err)
		}
	}
	before := browserCaptureQuota(t, f.admin)
	for _, table := range []string{"storage_budget", "control_budget"} {
		if _, err := f.admin.Exec(`UPDATE ` + table + ` SET max_bytes=GREATEST(used_bytes,1),max_rows=GREATEST(used_rows,1)`); err != nil {
			t.Fatal(err)
		}
	}
	lock, err := f.admin.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback() }()
	for _, table := range []string{"storage_budget", "control_budget"} {
		if _, err := lock.Exec(`SELECT id FROM ` + table + ` FOR UPDATE`); err != nil {
			t.Fatal(err)
		}
	}
	data, err := f.db.DB.Connx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = data.Close() }()
	requireBrowserPortClaim(t, store, a.ID, 31151, true)
	requireBrowserPortClaim(t, store, a.ID, 31151, true)
	requireBrowserPortClaim(t, store, b.ID, 31151, false)
	ended := time.Now().UTC()
	a.Status, a.CompletedAt, a.ProcessExited = "completed", &ended, true
	bounded, cancel := context.WithTimeout(ctx, time.Second)
	updateErr := store.Update(bounded, a.ID, a.BrowserCaptureProgress)
	cancel()
	if updateErr != nil {
		t.Fatal("port reservation broke prepaid finalization", updateErr)
	}
	requireBrowserPortClaim(t, store, b.ID, 31151, true)
	_ = data.Close()
	if err := lock.Rollback(); err != nil {
		t.Fatal(err)
	}
	if after := browserCaptureQuota(t, f.admin); after != before {
		t.Fatal("port claim/stop changed accounting under full quota", before, after)
	}
}

func TestLiveBrowserProxyPortMigrationPreservesUnknownLegacyAndAccounting(t *testing.T) {
	f := browserCaptureDatabase(t)
	browserCaptureMigrate(t, f.dsn, 50)
	store, ctx := f.db.NewBrowserCaptureStore(), context.Background()
	legacy, prelaunch := browserCaptureFixture(), browserPortSession()
	for _, session := range []model.BrowserCaptureSession{legacy, prelaunch} {
		if _, _, err := store.Create(ctx, session); err != nil {
			t.Fatal(err)
		}
	}
	before := browserCaptureQuota(t, f.admin)
	browserCaptureMigrate(t, f.dsn, 51)
	if after := browserCaptureQuota(t, f.admin); after != before {
		t.Fatal("port migration charged already prepaid sessions", before, after)
	}
	for _, id := range []string{legacy.ID, prelaunch.ID} {
		var port int
		if err := f.admin.Get(&port, `SELECT proxy_port FROM browser_capture_sessions WHERE id=$1`, id); err != nil || port != -1 {
			t.Fatal("migration trusted missing legacy launch progress", id, port, err)
		}
	}
	fresh := browserPortSession()
	if _, _, err := store.Create(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	var freshPort int
	if err := f.admin.Get(&freshPort, `SELECT proxy_port FROM browser_capture_sessions WHERE id=$1`, fresh.ID); err != nil || freshPort != 0 {
		t.Fatal("new session did not retain its known prelaunch marker", freshPort, err)
	}
	requireBrowserPortClaim(t, store, fresh.ID, 31161, false)
	var version uint
	var dirty bool
	if err := f.admin.QueryRow(`SELECT version,dirty FROM schema_migrations`).Scan(&version, &dirty); err != nil || version != 51 || dirty {
		t.Fatal("port migration ledger is not current", version, dirty, err)
	}
	if err := store.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	requireBrowserPortClaim(t, store, fresh.ID, 31161, false)
	if _, err := f.admin.Exec(`UPDATE browser_capture_sessions SET progress=progress||'{"process_exited":true}'::jsonb WHERE id=$1`, legacy.ID); err != nil {
		t.Fatal(err)
	}
	// Even without StartedAt, a migrated session could have crashed after exec.Start.
	next := browserPortSession()
	if _, _, err := store.Create(ctx, next); err != nil {
		t.Fatal(err)
	}
	requireBrowserPortClaim(t, store, next.ID, 31161, false)
	if _, err := f.admin.Exec(`UPDATE browser_capture_sessions SET progress=progress||'{"process_exited":true}'::jsonb WHERE id=$1`, prelaunch.ID); err != nil {
		t.Fatal(err)
	}
	requireBrowserPortClaim(t, store, next.ID, 31161, true)
	browserCaptureQuota(t, f.admin)
}
