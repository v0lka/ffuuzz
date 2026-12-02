package db

import (
	"context"
	"fmt"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Uses the dedicated opt-in disposable database, including storage quota
// triggers, durable commits, signature locking and the actual store methods.
// Filesystem and HTTP costs are deliberately excluded from these measurements.
func BenchmarkEvidenceDatabaseStages(b *testing.B) {
	for _, stage := range []string{"create_with_pending", "set_ready", "campaign_counters"} {
		b.Run(stage, func(b *testing.B) {
			d := performanceDatabase(b)
			ctx := context.Background()
			logger := zerolog.Nop()
			fs, as, cs := NewFindingStore(d.DB, logger), NewArtifactStore(d.DB, logger), NewCampaignStore(d.DB, logger)
			campaignID := uuid.NewString()
			if _, err := d.DB.ExecContext(ctx, `INSERT INTO campaigns(id,name) VALUES($1,'evidence benchmark')`, campaignID); err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() {
				_, _ = d.DB.ExecContext(ctx, `DELETE FROM findings WHERE campaign_id=$1`, campaignID)
				_, _ = d.DB.ExecContext(ctx, `DELETE FROM campaigns WHERE id=$1`, campaignID)
			})
			makeFinding := func(i int) (model.Finding, model.Artifact) {
				f := model.Finding{ID: uuid.NewString(), CampaignID: campaignID, Signature: fmt.Sprint(i), Type: model.FindingServerError, Status: model.FindingUnconfirmed, CreatedAt: time.Now(), Method: "GET", Endpoint: "/bench"}
				a := model.Artifact{ID: uuid.NewString(), FindingID: f.ID, FilePath: campaignID + "/" + f.ID + ".json", CreatedAt: time.Now()}
				return f, a
			}
			fixture, receipt := makeFinding(-1)
			if err := fs.CreateWithArtifact(ctx, fixture, receipt); err != nil {
				b.Fatal(err)
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				var err error
				switch stage {
				case "create_with_pending":
					f, a := makeFinding(i)
					err = fs.CreateWithArtifact(ctx, f, a)
				case "set_ready":
					err = as.SetPublication(ctx, model.Artifact{FindingID: fixture.ID, State: "READY", SizeBytes: 16 << 10, SHA256: "benchmark-digest"})
				case "campaign_counters":
					err = cs.IncrementTests(ctx, campaignID, 1)
				}
				if err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
