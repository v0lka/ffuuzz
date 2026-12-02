package db

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/lib/pq"
	"github.com/rs/zerolog"
)

// findingReadFixture uses only the guarded disposable database and synthetic data.
type findingReadFixture struct {
	db          *Database
	campaignIDs []string
	findingID   string
	signature   string
	since       time.Time
}

// newFindingReadFixture keeps bulk loading, statistics and cleanup outside timings.
func newFindingReadFixture(tb testing.TB, n int) findingReadFixture {
	tb.Helper()
	d := performanceDatabase(tb)
	ctx := context.Background()
	f := findingReadFixture{db: d, campaignIDs: make([]string, 10), signature: fmt.Sprint(n)}
	for i := range f.campaignIDs {
		f.campaignIDs[i] = uuid.NewString()
	}
	ids := pq.Array(f.campaignIDs)
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO campaigns(id,name) SELECT unnest($1::uuid[]),'finding read benchmark'`, ids); err != nil {
		tb.Fatal(err)
	}

	// Delete children first so the unindexed baseline does not do repeated FK scans.
	tb.Cleanup(func() {
		queries := []string{
			`DELETE FROM artifacts WHERE id IN (SELECT a.id FROM artifacts a JOIN findings f ON a.finding_id=f.id WHERE f.campaign_id=ANY($1) LIMIT 1000)`,
			`VACUUM artifacts`,
			`DELETE FROM findings WHERE id IN (SELECT id FROM findings WHERE campaign_id=ANY($1) LIMIT 1000)`,
			`DELETE FROM campaigns WHERE id=ANY($1)`,
		}
		for _, query := range queries {
			var args []any
			if query != "VACUUM artifacts" {
				args = []any{ids}
			}
			for {
				result, err := d.DB.ExecContext(context.Background(), query, args...)
				if err != nil {
					tb.Errorf("clean finding read fixture: %v", err)
					break
				}
				rows, err := result.RowsAffected()
				if err != nil {
					tb.Errorf("count fixture cleanup: %v", err)
				}
				if rows == 0 || query == "VACUUM artifacts" || err != nil {
					break
				}
			}
		}
	})

	// Repeated timestamps exercise ordering ties; filters remain independently useful.
	for start := 1; start <= n; start += 1000 {
		end := min(start+999, n)
		_, err := d.DB.ExecContext(ctx, `INSERT INTO findings(id,campaign_id,type,status,signature,created_at,method,endpoint,details)
	 SELECT gen_random_uuid(),($1::uuid[])[1+(n-1)%10],
	 (ARRAY['SERVER_ERROR','TIMEOUT','RESPONSE_DIFF'])[1+n%3],
	 CASE WHEN n%100=0 THEN 'CONFIRMED' ELSE 'UNCONFIRMED' END,n::text,
	 '2026-01-01 00:00:00+00'::timestamptz+(n/8)*interval '1 millisecond','GET','/benchmark/'||n,
	 '{"http_status":500}'::jsonb FROM generate_series($2::integer,$3::integer) n`, ids, start, end)
		if err != nil {
			tb.Fatal(err)
		}
	}
	// Bounded statements avoid repeatedly updating the quota row within one huge command.
	for start := 1; start <= n; start += 1000 {
		_, err := d.DB.ExecContext(ctx, `INSERT INTO artifacts(id,finding_id,file_path,created_at,size_bytes)
	 SELECT gen_random_uuid(),id,campaign_id::text||'/'||id::text||'.json',created_at,0
	 FROM findings WHERE campaign_id=ANY($1) AND signature::integer BETWEEN $2 AND $3 ORDER BY created_at,id`, ids, start, min(start+999, n))
		if err != nil {
			tb.Fatal(err)
		}
	}
	if err := d.DB.GetContext(ctx, &f.findingID, `SELECT id FROM findings WHERE campaign_id=$1 AND signature=$2`, f.campaignIDs[9], f.signature); err != nil {
		tb.Fatal(err)
	}
	f.since = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(n/16) * time.Millisecond)
	for _, query := range []string{"ANALYZE findings", "ANALYZE artifacts"} {
		if _, err := d.DB.ExecContext(ctx, query); err != nil {
			tb.Fatal(err)
		}
	}
	return f
}

// BenchmarkFindingReads includes decoding and artifact enrichment used by REST/MCP.
func BenchmarkFindingReads(b *testing.B) {
	for _, n := range []int{10000, 100000} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			fixture := newFindingReadFixture(b, n)
			ctx := context.Background()
			fs := NewFindingStore(fixture.db.DB, zerolog.Nop())
			as := NewArtifactStore(fixture.db.DB, zerolog.Nop())

			// Point lookups and signature checks cover the campaign and detail paths.
			b.Run("detail", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					f, err := fs.GetByID(ctx, fixture.findingID)
					if err != nil || f == nil || f.ArtifactID == "" {
						b.Fatalf("finding detail: %v %v", f, err)
					}
				}
			})
			b.Run("artifact", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					a, err := as.GetByFindingID(ctx, fixture.findingID)
					if err != nil || a == nil {
						b.Fatalf("artifact detail: %v %v", a, err)
					}
				}
			})
			b.Run("signature", func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					found, err := fs.ExistsBySignature(ctx, fixture.campaignIDs[9], fixture.signature)
					if err != nil || !found {
						b.Fatalf("signature: %v %v", found, err)
					}
				}
			})

			// Lists vary selectivity and include a deep offset without changing the API.
			cases := []struct {
				name, campaign, kind, status string
				since                        *time.Time
				offset                       int
			}{
				{name: "global"},
				{name: "campaign", campaign: fixture.campaignIDs[9]},
				{name: "status", status: "CONFIRMED"},
				{name: "filtered", campaign: fixture.campaignIDs[9], kind: "TIMEOUT", status: "CONFIRMED", since: &fixture.since},
				{name: "deep_offset", offset: n / 2},
			}
			for _, tc := range cases {
				b.Run(tc.name, func(b *testing.B) {
					b.ReportAllocs()
					for i := 0; i < b.N; i++ {
						rows, err := fs.ListAll(ctx, tc.campaign, tc.kind, tc.status, tc.since, 50, tc.offset)
						if err != nil || len(rows) == 0 || len(rows) > 50 || rows[0].ArtifactID == "" {
							b.Fatalf("list count=%d: %v", len(rows), err)
						}
					}
				})
			}
		})
	}
}

// TestLiveFindingReadPlans records actual planner choices on a large analyzed table.
func TestLiveFindingReadPlans(t *testing.T) {
	fixture := newFindingReadFixture(t, 100000)
	ctx := context.Background()

	// Explain the same list builder used by the store, not a reduced column projection.
	for _, name := range []string{"global", "campaign", "status", "filtered", "deep_offset"} {
		q := newFindingsQuery()
		offset := 0
		switch name {
		case "campaign":
			q.withCampaign(fixture.campaignIDs[9])
		case "status":
			q.withStatus("CONFIRMED")
		case "filtered":
			q.withCampaign(fixture.campaignIDs[9])
			q.withType("TIMEOUT")
			q.withStatus("CONFIRMED")
			q.withSince(&fixture.since)
		case "deep_offset":
			offset = 50000
		}
		query, args := q.build(50, offset)
		var plan string
		if err := fixture.db.DB.GetContext(ctx, &plan, "EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) "+query, args...); err != nil {
			t.Fatal(err)
		}
		t.Logf("PLAN %s: %s", name, plan)
	}

	// The artifact lookup used to scan every receipt even for one finding.
	var plan string
	if err := fixture.db.DB.GetContext(ctx, &plan, `EXPLAIN (ANALYZE, BUFFERS, FORMAT JSON) SELECT id FROM artifacts WHERE finding_id=$1 ORDER BY created_at DESC,id DESC LIMIT 1`, fixture.findingID); err != nil {
		t.Fatal(err)
	}
	t.Logf("PLAN artifact: %s", plan)
}
