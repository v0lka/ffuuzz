package db

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Exercise the actual driver boundary using metadata without replay or target traffic.
func TestLiveRecordingLookupBeyondPostgresParameterLimit(t *testing.T) {
	d := performanceDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	host := uuid.NewString() + ".large-selection.test"
	t.Cleanup(func() { _, _ = d.DB.Exec("DELETE FROM recordings WHERE target_host=$1", host) })
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO recordings(id,schema_version,created_at,target_scheme,target_host,target_port,target_path,entry_count)
 SELECT gen_random_uuid(),1,now(),'http',$1,80,'/seed',0 FROM generate_series(1,65536)`, host); err != nil {
		t.Fatal(err)
	}
	var ids []string
	if err := d.DB.SelectContext(ctx, &ids, "SELECT id::text FROM recordings WHERE target_host=$1", host); err != nil {
		t.Fatal(err)
	}
	rows, err := NewRecordingStore(d.DB, zerolog.Nop()).GetByIDs(ctx, ids)
	if err != nil || len(rows) != 65536 {
		t.Fatalf("large selection failed: rows=%d, error=%v", len(rows), err)
	}
}
