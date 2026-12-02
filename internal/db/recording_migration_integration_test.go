package db

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"ffuuzz/internal/model"

	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"
)

// Each fixture has its own schema, migration ledger and connections. The
// acceptance database's real schema and existing fixtures remain untouched.
func migrationFixture(t testing.TB, version uint) string {
	t.Helper()
	d := performanceDatabase(t)
	schema := "upgrade_" + uuid.NewString()[:8]
	if _, err := d.DB.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec("DROP SCHEMA " + schema + " CASCADE") })
	u, err := url.Parse(os.Getenv("FFUUZZ_FIX_TEST_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	dsn := u.String()
	if version != 0 {
		src, err := iofs.New(migrationsFS, "migrations")
		if err != nil {
			t.Fatal(err)
		}
		m, err := migrate.NewWithSourceInstance("iofs", src, dsn)
		if err != nil {
			t.Fatal(err)
		}
		err = m.Migrate(version)
		srcErr, dbErr := m.Close()
		if err != nil || srcErr != nil || dbErr != nil {
			t.Fatal(err, srcErr, dbErr)
		}
	}
	return dsn
}

func TestLiveRecordingMigrationsPreserveLegacySessions(t *testing.T) {
	for _, version := range []uint{0, 1, 2, 24} {
		t.Run(fmt.Sprint(version), func(t *testing.T) {
			dsn := migrationFixture(t, version)
			raw, err := sqlx.Connect("postgres", dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = raw.Close() }()
			if version == 24 {
				if _, err := raw.Exec("DROP INDEX idx_recordings_endpoint; CREATE UNIQUE INDEX idx_recordings_endpoint ON recordings(target_scheme,target_host,target_port,target_path)"); err != nil {
					t.Fatal(err)
				}
			}
			ids := []string{uuid.NewString(), uuid.NewString()}
			cid, fid := uuid.NewString(), uuid.NewString()
			if version != 0 {
				// Version 2 admitted several sessions for the same origin; no invented
				// endpoint or merging may change their identities or selection.
				for _, id := range ids {
					extra := ""
					if version >= 3 {
						extra = ",target_path"
					}
					value := ""
					if version >= 3 {
						value = ",'/" + id + "'"
					}
					if _, err := raw.Exec("INSERT INTO recordings(id,created_at,target_scheme,target_host,target_port,entry_count"+extra+") VALUES($1,now(),'http','legacy.test',80,1"+value+")", id); err != nil {
						t.Fatal(err)
					}
					if _, err := raw.Exec("INSERT INTO exchanges(recording_id,request_id,started_at,duration_ms,req_method,req_path,resp_status,seq_order,req_body_b64,resp_body_b64,req_headers) VALUES($1,'legacy',now(),7,'POST','/actual',201,0,'YWJj','eHl6','{\"X-Kept\":[\"yes\"]}'::jsonb)", id); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := raw.Exec("INSERT INTO campaigns(id,name) VALUES($1,'legacy')", cid); err != nil {
					t.Fatal(err)
				}
				if _, err := raw.Exec("INSERT INTO campaign_recordings(campaign_id,recording_id) VALUES($1,$2),($1,$3)", cid, ids[0], ids[1]); err != nil {
					t.Fatal(err)
				}
				if _, err := raw.Exec("INSERT INTO findings(id,campaign_id,type,signature,method,endpoint,seed_recording_id) VALUES($1,$2,'SERVER_ERROR','legacy','POST','/actual',$3)", fid, cid, ids[1]); err != nil {
					t.Fatal(err)
				}
			}
			for attempt := 0; attempt < 2; attempt++ {
				upgraded, err := Open(dsn, zerolog.Nop())
				if err != nil {
					t.Fatal(err)
				}
				if err := upgraded.Close(); err != nil {
					t.Fatal(err)
				}
				var dirty bool
				if err := raw.Get(&dirty, "SELECT dirty FROM schema_migrations"); err != nil || dirty {
					t.Fatal("dirty upgrade", dirty, err)
				}
				if version != 0 {
					var count int
					if err := raw.Get(&count, "SELECT count(*) FROM exchanges WHERE recording_id IN ($1,$2) AND request_id='legacy' AND req_path='/actual' AND req_body_b64='YWJj' AND resp_body_b64='eHl6' AND req_headers='{\"X-Kept\":[\"yes\"]}'::jsonb", ids[0], ids[1]); err != nil || count != 2 {
						t.Fatal("lost exchanges", count, err)
					}
					if err := raw.Get(&count, "SELECT count(*) FROM campaign_recordings WHERE campaign_id=$1 AND recording_id IN ($2,$3)", cid, ids[0], ids[1]); err != nil || count != 2 {
						t.Fatal("lost campaign selection", count, err)
					}
					if err := raw.Get(&count, "SELECT count(*) FROM findings WHERE id=$1 AND seed_recording_id=$2", fid, ids[1]); err != nil || count != 1 {
						t.Fatal("lost finding reference", count, err)
					}
					if version < 3 {
						if err := raw.Get(&count, "SELECT count(*) FROM recordings WHERE target_path='' AND id IN ($1,$2)", ids[0], ids[1]); err != nil || count != 2 {
							t.Fatal("invented legacy paths", count, err)
						}
					}
				}
			}
			// Unknown paths and scenarios can coexist; only live proxy buckets are unique.
			for i := 0; i < 2; i++ {
				if _, err := raw.Exec("INSERT INTO recordings(id,created_at,target_scheme,target_host,target_port) VALUES($1,now(),'http','unknown.test',80)", uuid.NewString()); err != nil {
					t.Fatal(err)
				}
			}
			id := uuid.NewString()
			if _, err := raw.Exec("INSERT INTO recordings(id,created_at,target_scheme,target_host,target_port,target_path,kind,source,appendable) VALUES($1,now(),'http','known.test',80,'/','independent','proxy',TRUE)", id); err != nil {
				t.Fatal(err)
			}
			if _, err := raw.Exec("INSERT INTO recordings(id,created_at,target_scheme,target_host,target_port,target_path,kind,source,appendable) VALUES($1,now(),'http','known.test',80,'/','independent','proxy',TRUE)", uuid.NewString()); err == nil {
				t.Fatal("known endpoint uniqueness lost")
			}
			// Capture into a concrete path never appends to an unknown legacy session.
			store := NewRecordingStore(raw, zerolog.Nop())
			capture := model.RecordingSession{SchemaVersion: 1, CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Port: 80}, Entries: []model.Exchange{{RequestID: "new", StartedAt: time.Now().UTC(), Request: model.RequestData{Method: "GET", Path: "/new"}, Response: model.ResponseData{Status: 200}}}}
			capture.Target.Host = "legacy.test"
			capture.Target.Path = "/new"
			captured, created, err := store.FindOrAppend(context.Background(), capture)
			if err != nil || !created {
				t.Fatal(captured, created, err)
			}
			again, created, err := store.FindOrAppend(context.Background(), capture)
			if err != nil || created || again != captured {
				t.Fatal(again, created, err)
			}
		})
	}
}

func TestLiveRecordingMigrationRollbackKeepsUnknownSessions(t *testing.T) {
	dsn := migrationFixture(t, 0)
	d, err := Open(dsn, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = d.Close() }()
	// Keep the explicit failed SQL transaction on this one connection until rollback.
	d.DB.SetMaxOpenConns(1)
	for i := 0; i < 2; i++ {
		if _, err := d.DB.Exec("INSERT INTO recordings(id,created_at,target_scheme,target_host,target_port) VALUES($1,now(),'http','rollback.test',80)", uuid.NewString()); err != nil {
			t.Fatal(err)
		}
	}
	down, err := migrationsFS.ReadFile("migrations/025_legacy_recording_paths.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(string(down)); err == nil {
		t.Fatal("old unique index admitted ambiguous unknown paths")
	}
	if _, err := d.DB.Exec("ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := d.DB.Get(&n, "SELECT count(*) FROM recordings WHERE target_host='rollback.test'"); err != nil || n != 2 {
		t.Fatal("rollback removed legacy sessions", n, err)
	}
	// The failed DDL must also restore the partial index.
	if _, err := d.DB.Exec("INSERT INTO recordings(id,created_at,target_scheme,target_host,target_port) VALUES($1,now(),'http','rollback.test',80)", uuid.NewString()); err != nil {
		t.Fatal("failed rollback lost unknown-path index policy", err)
	}
}
