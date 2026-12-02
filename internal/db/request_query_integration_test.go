package db

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"ffuuzz/internal/recorder"
	"ffuuzz/internal/replayer"
	"github.com/golang-migrate/migrate/v4"
	"github.com/golang-migrate/migrate/v4/source/iofs"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"
)

// INSERT, COPY and staged publication preserve the same request-target contract.
func TestLiveEmptyQuerySurvivesStorageExportAndReplay(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	store := d.NewRecordingStore(zerolog.Nop())
	for _, count := range []int{1, 16, 1024} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			host := uuid.NewString() + ".query.invalid"
			t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM recordings WHERE target_host=$1`, host) })
			session := model.RecordingSession{ID: uuid.NewString(), SchemaVersion: 1, Kind: model.RecordingIndependent, Source: "har", CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Host: host, Port: 80, Path: "/action"}}
			for i := range count {
				session.Entries = append(session.Entries, recorder.TxRecordToExchange(recorder.TxRecord{RequestID: fmt.Sprint(i), Time: session.CreatedAt, Method: "GET", URL: "http://" + host + "/action?"}))
			}
			if _, err := store.Upsert(ctx, session); err != nil {
				t.Fatal(err)
			}
			loaded, err := store.GetByID(ctx, session.ID, true, 0)
			if err != nil || len(loaded.Entries) != count || !loaded.Entries[0].Request.ForceQuery {
				t.Fatal(loaded, err)
			}
			entries, _, err := store.ReadEntries(ctx, session.ID, 1, 0, 64)
			if err != nil || len(entries) != 1 || !entries[0].Request.ForceQuery {
				t.Fatal(entries, err)
			}
			entries, err = store.CURLExchanges(ctx, session.ID, "", 0)
			if err != nil || len(entries) != 1 || !entries[0].Request.ForceQuery {
				t.Fatal(entries, err)
			}
			seen := 0
			if err := store.VisitCorpusWithin(ctx, []string{session.ID}, model.DefaultStorageLimits(), func(seed model.RecordingSession) error {
				if !seed.Entries[0].Request.ForceQuery {
					t.Fatal("corpus lost empty query")
				}
				seen++
				return nil
			}); err != nil || seen != count {
				t.Fatal(seen, err)
			}

			// Streaming JSON export and common JSON import retain the new optional field.
			service := operations.NewEphemeral(operations.Config{Recordings: store})
			defer func() { _ = service.Close(ctx) }()
			var exported bytes.Buffer
			if err := service.WriteRecordingsExport(ctx, &exported, operations.RecordingFilterInput{Host: host}); err != nil {
				t.Fatal(err)
			}
			var envelope struct {
				Sessions []model.RecordingSession `json:"sessions"`
			}
			if err := json.Unmarshal(exported.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			envelope.Sessions[0].ID = uuid.NewString()
			encoded, err := json.Marshal(envelope)
			if err != nil {
				t.Fatal(err)
			}
			out, err := service.Import(ctx, operations.ImportInput{Format: "json", Data: string(encoded)})
			if err != nil || out.Imported != 1 {
				t.Fatal(out, err)
			}
			imported, err := store.GetByID(ctx, envelope.Sessions[0].ID, true, 0)
			if err != nil || !imported.Entries[0].Request.ForceQuery {
				t.Fatal(imported, err)
			}

			// A real HTTP server observes the exact target after a fresh database read.
			received := make(chan string, 1)
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { received <- r.RequestURI; w.WriteHeader(204) }))
			defer target.Close()
			result := replayer.New(nil, zerolog.Nop()).ReplayExchange(ctx, imported.Entries[0], target.URL, nil)
			if result.Err != nil || result.StatusCode != 204 {
				t.Fatal(result.Err, result.StatusCode)
			}
			if uri := <-received; uri != "/action?" {
				t.Fatal(uri)
			}
		})
	}
}

// Upgrade at a full quota keeps legacy bytes intact and reconciles the added field.
func TestLiveEmptyQueryMigrationPreservesLegacyAndBudget(t *testing.T) {
	dsn := migrationFixture(t, 38)
	raw, err := sqlx.Connect("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Close() }()
	id := uuid.NewString()
	if _, err := raw.Exec(`INSERT INTO recordings(id,created_at,target_scheme,target_host,target_port,target_path,entry_count) VALUES($1,now(),'http','legacy.invalid',80,'/action',1)`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`INSERT INTO exchanges(recording_id,request_id,started_at,duration_ms,req_method,req_path,req_query,resp_status,seq_order) VALUES($1,'legacy',now(),1,'GET','/action','',200,0)`, id); err != nil {
		t.Fatal(err)
	}
	var before int64
	if err := raw.Get(&before, `SELECT used_bytes FROM storage_budget WHERE id`); err != nil {
		t.Fatal(err)
	}
	if _, err := raw.Exec(`UPDATE storage_budget SET max_bytes=GREATEST(used_bytes,1),max_rows=GREATEST(used_rows,1) WHERE id`); err != nil {
		t.Fatal(err)
	}
	source, err := iofs.New(migrationsFS, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	migrations, err := migrate.NewWithSourceInstance("iofs", source, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		srcErr, dbErr := migrations.Close()
		if srcErr != nil || dbErr != nil {
			t.Error(srcErr, dbErr)
		}
	}()
	if err := migrations.Migrate(39); err != nil {
		t.Fatal(err)
	}
	var marker bool
	if err := raw.Get(&marker, `SELECT req_force_query FROM exchanges WHERE recording_id=$1`, id); err != nil || marker {
		t.Fatal(marker, err)
	}
	assertBytes := func(expected int64) {
		t.Helper()
		var got int64
		if err := raw.Get(&got, `SELECT used_bytes FROM storage_budget WHERE id`); err != nil || got != expected {
			t.Fatal("quota drift", got, expected, err)
		}
	}
	var added int64
	if err := raw.Get(&added, `SELECT octet_length(to_jsonb(e)::text)-octet_length((to_jsonb(e)-'req_force_query')::text) FROM exchanges e WHERE recording_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	assertBytes(before + added)
	if _, err := raw.Exec(`UPDATE exchanges SET req_force_query=TRUE WHERE recording_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	assertBytes(before + added - 1)
	if err := migrations.Migrate(38); err != nil {
		t.Fatal(err)
	}
	assertBytes(before)
	if err := migrations.Migrate(39); err != nil {
		t.Fatal(err)
	}
	assertBytes(before + added)
}
