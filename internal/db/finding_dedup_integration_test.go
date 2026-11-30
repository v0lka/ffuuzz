package db

import (
	"context"
	"errors"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
	"sync"
	"testing"
	"time"
)

func TestLiveFindingSignatureConcurrency(t *testing.T) {
	database := performanceDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	campaign := uuid.NewString()
	if _, err := database.DB.ExecContext(ctx, "INSERT INTO campaigns(id,name) VALUES($1,'signature concurrency')", campaign); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = database.DB.ExecContext(context.Background(), "DELETE FROM findings WHERE campaign_id=$1", campaign)
		_, _ = database.DB.ExecContext(context.Background(), "DELETE FROM campaigns WHERE id=$1", campaign)
	}()
	store := NewFindingStore(database.DB, zerolog.Nop())
	start := make(chan struct{})
	results := make(chan error, 20)
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			results <- store.Create(ctx, model.Finding{ID: uuid.NewString(), CampaignID: campaign, Type: model.FindingTimeout, Status: model.FindingConfirmed, Signature: "same", CreatedAt: time.Now(), Method: "GET", Endpoint: "/probe", Reproducibility: 1, Severity: model.SeverityHigh})
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	created, duplicates := 0, 0
	for err := range results {
		switch {
		case err == nil:
			created++
		case errors.Is(err, model.ErrDuplicateFinding):
			duplicates++
		default:
			t.Fatal(err)
		}
	}
	if created != 1 || duplicates != 19 {
		t.Fatalf("created=%d duplicate=%d", created, duplicates)
	}
	var count, confirmed int
	if err := database.DB.GetContext(ctx, &count, "SELECT count(*) FROM findings WHERE campaign_id=$1", campaign); err != nil {
		t.Fatal(err)
	}
	if err := database.DB.GetContext(ctx, &confirmed, "SELECT count(*) FROM findings WHERE campaign_id=$1 AND confirmed_at IS NOT NULL AND reproducibility=1 AND severity='HIGH'", campaign); err != nil {
		t.Fatal(err)
	}
	if count != 1 || confirmed != 1 {
		t.Fatal("duplicate or lost confirmation data", count, confirmed)
	}
	// The signature namespace is campaign-specific.
	other := uuid.NewString()
	if _, err := database.DB.ExecContext(ctx, "INSERT INTO campaigns(id,name) VALUES($1,'other campaign')", other); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = database.DB.ExecContext(context.Background(), "DELETE FROM findings WHERE campaign_id=$1", other)
		_, _ = database.DB.ExecContext(context.Background(), "DELETE FROM campaigns WHERE id=$1", other)
	}()
	if err := store.Create(ctx, model.Finding{ID: uuid.NewString(), CampaignID: other, Type: model.FindingTimeout, Status: model.FindingUnconfirmed, Signature: "same", CreatedAt: time.Now(), Method: "GET", Endpoint: "/probe"}); err != nil {
		t.Fatal("cross-campaign collision", err)
	}
}
