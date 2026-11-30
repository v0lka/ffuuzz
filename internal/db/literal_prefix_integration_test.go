package db

import (
	"context"
	"testing"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Direct store callers pass the same literal selector as REST/MCP application ports.
func TestLiveLiteralRecordingPrefixesAcrossStores(t *testing.T) {
	d := performanceDatabase(t)
	host := uuid.NewString() + ".literal.invalid"
	ctx := context.Background()
	literal, lookalike := uuid.NewString(), uuid.NewString()
	for id, path := range map[string]string{literal: `/a_%\/one`, lookalike: "/abXYZ/two"} {
		if _, err := d.DB.Exec(`INSERT INTO recordings(id,schema_version,created_at,target_scheme,target_host,target_port,target_path,entry_count,kind) VALUES($1,1,now(),'https',$2,443,$3,0,'independent')`, id, host, path); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM recordings WHERE target_host=$1`, host) })
	store := NewRecordingStore(d.DB, zerolog.Nop())
	filter := model.RecordingFilter{Host: host, PathPrefix: `/a_%\`}
	rows, err := store.List(ctx, 50, 0, filter)
	if err != nil || len(rows) != 1 || rows[0].ID != literal {
		t.Fatalf("literal list: %v %v", rows, err)
	}
	var exported []string
	if err := store.WalkExport(ctx, filter, func(r model.RecordingSession, _ *model.Exchange) error { exported = append(exported, r.ID); return nil }); err != nil {
		t.Fatal(err)
	}
	if len(exported) != 1 || exported[0] != literal {
		t.Fatal("literal export selected lookalike", exported)
	}
	n, err := store.DeleteByPrefix(ctx, "https", host, 443, filter.PathPrefix)
	if err != nil || n != 1 {
		t.Fatal("literal delete", n, err)
	}
	remaining, err := store.GetByID(ctx, lookalike, false, 0)
	if err != nil || remaining == nil {
		t.Fatal("lookalike was deleted", err)
	}
}
