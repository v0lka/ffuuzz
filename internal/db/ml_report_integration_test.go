package db

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/rs/zerolog"
)

func TestLiveMLReportRetainsSafeReceiptWithoutArtifacts(t *testing.T) {
	d, id := campaignReportFixture(t, 1)
	value := .9
	score := model.MLScore{Detector: "embeddings", State: "ready", Score: &value, Threshold: .25, AlgorithmVersion: "cosine-clean-centroid-v1", FeatureSchemaVersion: 1, Samples: 3, ScopeSHA256: strings.Repeat("a", 64), InputSHA256: strings.Repeat("b", 64), MeasuredAt: time.Now(), ExpiresAt: time.Now().Add(time.Minute), Model: "test:latest", ModelDigest: strings.Repeat("c", 64), Dimension: 384, Limitations: []string{"PRIVATE_LIMITATION"}}
	details, _ := json.Marshal(map[string]any{"ml": score, "private": "PRIVATE_DETAILS"})
	if _, err := d.DB.Exec(`UPDATE findings SET type=$2,severity='INFO',details=$3 WHERE campaign_id=$1`, id, model.FindingEmbedding, string(details)); err != nil {
		t.Fatal(err)
	}
	store := NewCampaignStore(d.DB, zerolog.Nop())
	snapshot, err := store.CampaignReportSnapshot(context.Background(), id)
	if err != nil || len(snapshot.Findings) != 1 || snapshot.Findings[0].MLScore == nil {
		t.Fatal(snapshot, err)
	}
	s := operations.NewEphemeral(operations.Config{Reports: store})
	defer func() { _ = s.Close(context.Background()) }()
	for _, format := range []string{"json", "html", "markdown", "csv", "pdf"} {
		out, err := s.CampaignReport(context.Background(), operations.CampaignReportInput{CampaignID: id, Options: findingreport.CampaignOptions{Format: format}})
		if err != nil {
			t.Fatal(format, err)
		}
		if format != "pdf" && (!strings.Contains(out.Content, "ml_score") || !strings.Contains(out.Content, "model_digest") || strings.Contains(out.Content, "PRIVATE_DETAILS") || strings.Contains(out.Content, "PRIVATE_LIMITATION")) {
			t.Fatal("safe metadata receipt missing", format, out.Content)
		}
	}
	// Oversized metadata is omitted at the SQL boundary, not loaded then sliced.
	if _, err := d.DB.Exec(`UPDATE findings SET details=jsonb_set(details,'{ml,model}',to_jsonb($2::text)) WHERE campaign_id=$1`, id, strings.Repeat("x", 5000)); err != nil {
		t.Fatal(err)
	}
	snapshot, err = store.CampaignReportSnapshot(context.Background(), id)
	if err != nil || snapshot.Findings[0].MLScore != nil {
		t.Fatal("oversized score admitted", err)
	}
}
