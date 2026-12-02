package db

import (
	"context"
	"ffuuzz/internal/model"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

// Equal timestamps must produce disjoint, consistently ordered adjacent pages.
func TestLiveCatalogPaginationWithEqualTimestamps(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	campaigns := NewCampaignStore(d.DB, zerolog.Nop())
	recordings := d.NewRecordingStore(zerolog.Nop())
	ids := []string{uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()}
	host := uuid.NewString() + ".pagination.invalid"
	// Place this cohort ahead of unrelated acceptance fixtures without clearing them.
	var created time.Time
	if err := d.DB.GetContext(ctx, &created, "SELECT COALESCE(MAX(created_at),now()) + INTERVAL '1 day' FROM campaigns"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.DB.Exec("DELETE FROM campaigns WHERE id=ANY($1)", pq.Array(ids))
		_, _ = d.DB.Exec("DELETE FROM recordings WHERE target_host=$1", host)
	})
	for _, id := range ids {
		if _, err := d.DB.ExecContext(ctx, "INSERT INTO campaigns(id,name,created_at) VALUES($1,'pagination',$2)", id, created); err != nil {
			t.Fatal(err)
		}
		if _, err := d.DB.ExecContext(ctx, `INSERT INTO recordings(id,schema_version,created_at,target_scheme,target_host,target_port,target_path,entry_count)
 VALUES($1,1,$2,'http',$3,80,$4,0)`, id, created, host, "/page/"+id); err != nil {
			t.Fatal(err)
		}
	}
	want := slices.Clone(ids)
	slices.Sort(want)
	slices.Reverse(want)
	for _, status := range []string{"", "CREATED"} {
		var got []string
		for offset := 0; offset < len(ids); offset += 2 {
			page, err := campaigns.List(ctx, status, 2, offset)
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range page {
				got = append(got, row.ID)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("unstable campaign pages: got %v, want %v", got, want)
		}
	}
	for _, prefix := range []string{"", "/page"} {
		var got []string
		for offset := 0; offset < len(ids); offset += 2 {
			page, err := recordings.List(ctx, 2, offset, model.RecordingFilter{Host: host, PathPrefix: prefix})
			if err != nil {
				t.Fatal(err)
			}
			for _, row := range page {
				got = append(got, row.ID)
			}
		}
		if !slices.Equal(got, want) {
			t.Fatalf("unstable recording pages: got %v, want %v", got, want)
		}
	}
}
