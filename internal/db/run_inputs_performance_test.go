package db

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Include JSON encoding, quota accounting and durable commit, but exclude deletion.
func BenchmarkRunInputPublication(b *testing.B) {
	for _, count := range []int{128, 1000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			d := performanceDatabase(b)
			ctx := context.Background()
			store := NewCampaignStore(d.DB, zerolog.Nop())
			campaign := model.Campaign{ID: uuid.NewString(), Name: "publication benchmark", Status: model.CampaignCreated, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(), Config: model.CampaignConfig{Reproducibility: model.RunInputRetention{RetainInputs: true}}}
			if err := store.Create(ctx, campaign); err != nil {
				b.Fatal(err)
			}
			b.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, campaign.ID) })
			run := model.CampaignRun{ID: uuid.NewString(), CampaignID: campaign.ID, CreatedAt: time.Now().UTC(), Seed: 17, ConfigVersion: model.CampaignRunConfigVersion, AlgorithmVersion: model.CampaignRunAlgorithmVersion, Config: campaign.Config, RecordingIDs: []string{}}
			if err := store.BeginRun(ctx, &campaign, run); err != nil {
				b.Fatal(err)
			}
			// Both shapes contain about 8 MiB of synthetic payload, with different row counts.
			source := corpus.MemorySource{Sessions: make([]model.RecordingSession, count)}
			for i := range source.Sessions {
				source.Sessions[i] = model.RecordingSession{ID: uuid.NewString(), Kind: model.RecordingIndependent, SchemaVersion: 1, Target: model.TargetInfo{Scheme: "http", Host: "fixture.invalid", Port: 80, Path: "/fixture"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), Request: model.RequestData{Method: "POST", Path: "/fixture", BodyB64: strings.Repeat("c3ludGhldGlj", (8<<20)/count/12)}, Response: model.ResponseData{Status: 200}}}}
			}
			digest := source.Digest()
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				err := store.SaveRunInputs(ctx, run.ID, digest, nil, func(consume func(model.RecordingSession) error) error {
					for _, session := range source.Sessions {
						if err := consume(session); err != nil {
							return err
						}
					}
					return nil
				})
				if err != nil {
					b.Fatal(err)
				}
				b.StopTimer()
				if err := store.DeleteRunInputs(ctx, campaign.ID, run.ID); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
			}
		})
	}
}
