package db

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Measure complete atomic imports, excluding fixture deletion between iterations.
func BenchmarkImportPublication(b *testing.B) {
	for _, count := range []int{128, 1000} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			d := performanceDatabase(b)
			ctx := context.Background()
			store := NewRecordingStore(d.DB, zerolog.Nop())
			host := uuid.NewString() + ".publication.invalid"
			entries := make([]model.Exchange, count)
			for i := range entries {
				entries[i] = model.Exchange{RequestID: fmt.Sprint(i), StartedAt: time.Now().UTC(), Request: model.RequestData{Method: "POST", Path: "/fixture", Headers: map[string][]string{"X-Test": {"synthetic"}}, BodyB64: strings.Repeat("c3ludGhldGlj", (8<<20)/count/12)}, Response: model.ResponseData{Status: 200}}
			}
			b.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM recordings WHERE target_host=$1`, host) })
			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				session := model.RecordingSession{ID: uuid.NewString(), SchemaVersion: 1, CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Host: host, Port: 80, Path: "/fixture"}, Entries: entries}
				if inserted, err := store.Upsert(ctx, session); err != nil || !inserted {
					b.Fatal("import rejected", inserted, err)
				}
				b.StopTimer()
				if _, err := d.DB.Exec(`DELETE FROM recordings WHERE id=$1`, session.ID); err != nil {
					b.Fatal(err)
				}
				b.StartTimer()
			}
		})
	}
}
