package db

import (
	"context"
	"encoding/json"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"testing"
	"time"
)

// The data quota must not reject control receipts or subsequent terminal updates.
func TestLiveStopReceiptSurvivesFullEvidenceQuota(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	ledger := NewOperationStore(d.DB)
	var maxBytes, maxRows int64
	if err := d.DB.QueryRow(`SELECT max_bytes,max_rows FROM storage_budget WHERE id`).Scan(&maxBytes, &maxRows); err != nil {
		t.Fatal(err)
	}
	key := uuid.NewString()
	ids := []string{}
	t.Cleanup(func() {
		_, _ = d.DB.Exec(`UPDATE storage_budget SET max_bytes=$1,max_rows=$2 WHERE id`, maxBytes, maxRows)
		for _, id := range ids {
			_, _ = d.DB.Exec(`DELETE FROM operation_requests WHERE id=$1`, id)
		}
	})
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=GREATEST(used_bytes,1),max_rows=GREATEST(used_rows,1) WHERE id`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, kind := range []string{"stop_campaign", "stop_crawl", "stop_grpc_campaign"} {
		o := operations.Operation{ID: uuid.NewString(), Kind: kind, KeyHash: key + kind, Fingerprint: "fixture", Status: "QUEUED", ResourceID: uuid.NewString(), CreatedAt: now, UpdatedAt: now}
		accepted, created, err := ledger.Claim(ctx, o)
		if err != nil || !created {
			t.Fatal(kind, accepted, err)
		}
		ids = append(ids, o.ID)
		o.Status = "RUNNING"
		if err := ledger.Update(ctx, o); err != nil {
			t.Fatal(err)
		}
		o.Status = "COMPLETED"
		o.Result = json.RawMessage(`{"stopped":true}`)
		if err := ledger.Update(ctx, o); err != nil {
			t.Fatal(err)
		}
		duplicate, created, err := ledger.Claim(ctx, o)
		if err != nil || created || duplicate.Status != "COMPLETED" {
			t.Fatal(duplicate, err)
		}
	}
	ordinary := operations.Operation{ID: uuid.NewString(), Kind: "start_campaign", KeyHash: key + "ordinary", Fingerprint: "fixture", Status: "QUEUED", CreatedAt: now, UpdatedAt: now}
	if _, _, err := ledger.Claim(ctx, ordinary); operations.PublicError(err).Code != "STORAGE_LIMIT" {
		t.Fatal("ordinary receipt escaped full evidence quota", err)
	}
}
