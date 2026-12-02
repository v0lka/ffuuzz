package db

import (
	"context"
	"slices"
	"sort"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// TestLiveFindingPagesAndFilters crosses timestamp ties and combines every filter.
func TestLiveFindingPagesAndFilters(t *testing.T) {
	fixture := newFindingReadFixture(t, 200)
	ctx := context.Background()
	store := NewFindingStore(fixture.db.DB, zerolog.Nop())

	// Walk uneven pages and require each unchanged finding exactly once.
	var all []model.Finding
	seen := make(map[string]bool)
	for offset := 0; ; offset += 17 {
		page, err := store.ListAll(ctx, "", "", "", nil, 17, offset)
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		for _, f := range page {
			if seen[f.ID] {
				t.Fatalf("finding repeated across page boundaries: %s", f.ID)
			}
			if len(all) > 0 {
				prev := all[len(all)-1]
				if prev.CreatedAt.Before(f.CreatedAt) || (prev.CreatedAt.Equal(f.CreatedAt) && prev.ID <= f.ID) {
					t.Fatal("page order changed at a timestamp tie")
				}
			}
			seen[f.ID] = true
			all = append(all, f)
		}
	}
	if len(all) != 200 {
		t.Fatalf("paged findings: %d, want 200", len(all))
	}

	// Compare filtered pages to the complete result, including since's inclusive edge.
	since := all[80].CreatedAt
	cases := []struct {
		name, campaign, kind, status string
		since                        *time.Time
	}{
		{name: "global"},
		{name: "campaign", campaign: fixture.campaignIDs[9]},
		{name: "type", kind: "TIMEOUT"},
		{name: "status", status: "CONFIRMED"},
		{name: "since", since: &since},
		{name: "combined", campaign: fixture.campaignIDs[9], kind: "TIMEOUT", status: "CONFIRMED", since: &since},
		{name: "empty", campaign: uuid.NewString()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var expected []string
			for _, f := range all {
				if (tc.campaign == "" || f.CampaignID == tc.campaign) &&
					(tc.kind == "" || string(f.Type) == tc.kind) &&
					(tc.status == "" || string(f.Status) == tc.status) &&
					(tc.since == nil || !f.CreatedAt.Before(*tc.since)) {
					expected = append(expected, f.ID)
				}
			}
			start := min(3, len(expected))
			expected = expected[start:min(start+7, len(expected))]
			for attempt := 0; attempt < 3; attempt++ {
				page, err := store.ListAll(ctx, tc.campaign, tc.kind, tc.status, tc.since, 7, 3)
				if err != nil {
					t.Fatal(err)
				}
				var actual []string
				for _, f := range page {
					actual = append(actual, f.ID)
				}
				if !slices.Equal(actual, expected) {
					t.Fatalf("filtered page changed: got %v, want %v", actual, expected)
				}
			}
		})
	}

	// Missing rows and cancelled reads retain their existing store behavior.
	if missing, err := store.GetByID(ctx, uuid.NewString()); err != nil || missing != nil {
		t.Fatalf("missing finding: %v %v", missing, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.ListAll(cancelled, "", "", "", nil, 50, 0); err == nil {
		t.Fatal("cancelled list succeeded")
	}
}

// TestLiveFindingLatestReceiptConsistency prevents stale artifact links in metadata.
func TestLiveFindingLatestReceiptConsistency(t *testing.T) {
	fixture := newFindingReadFixture(t, 200)
	ctx := context.Background()
	fs := NewFindingStore(fixture.db.DB, zerolog.Nop())
	as := NewArtifactStore(fixture.db.DB, zerolog.Nop())

	// Insert newer receipts in reverse ID order to expose missing SQL tie-breakers.
	ids := []string{uuid.NewString(), uuid.NewString()}
	sort.Strings(ids)
	created := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	for i := len(ids) - 1; i >= 0; i-- {
		// Exercise the legacy READY defaults through ordinary quota-accounted SQL.
		if _, err := fixture.db.DB.ExecContext(ctx, `INSERT INTO artifacts(id,finding_id,file_path,created_at,size_bytes)
 VALUES($1,$2,$3,$4,0)`, ids[i], fixture.findingID, "synthetic/receipt.json", created); err != nil {
			t.Fatal(err)
		}
	}

	// A newer failed/pending receipt must not silently fall back to older ready data.
	for _, state := range []string{"PENDING", "FAILED", "READY"} {
		if _, err := fixture.db.DB.ExecContext(ctx, `UPDATE artifacts SET state=$2 WHERE id=$1`, ids[1], state); err != nil {
			t.Fatal(err)
		}
		detail, err := fs.GetByID(ctx, fixture.findingID)
		if err != nil || detail == nil || detail.ArtifactID != ids[1] {
			t.Fatalf("finding detail uses stale receipt: %v %v", detail, err)
		}
		receipt, err := as.GetByFindingID(ctx, fixture.findingID)
		if err != nil || receipt == nil || receipt.ID != ids[1] || receipt.State != state {
			t.Fatalf("artifact detail disagrees: %v %v", receipt, err)
		}
		page, err := fs.ListAll(ctx, fixture.campaignIDs[9], "", "", nil, 50, 0)
		if err != nil {
			t.Fatal(err)
		}
		matches := 0
		for _, f := range page {
			if f.ID == fixture.findingID {
				matches++
				if f.ArtifactID != ids[1] {
					t.Fatal("list uses a stale receipt")
				}
			}
		}
		if matches != 1 || len(page) != 20 {
			t.Fatalf("multiple receipts changed page cardinality: %d matches, %d rows", matches, len(page))
		}
	}

	// A finding without receipts is still returned with an empty artifact link.
	if _, err := fixture.db.DB.ExecContext(ctx, `DELETE FROM artifacts WHERE finding_id=$1`, fixture.findingID); err != nil {
		t.Fatal(err)
	}
	detail, err := fs.GetByID(ctx, fixture.findingID)
	if err != nil || detail == nil || detail.ArtifactID != "" {
		t.Fatalf("finding without receipt: %v %v", detail, err)
	}
}
