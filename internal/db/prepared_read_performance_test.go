package db

import (
	"context"
	"encoding/base64"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// preparedRecordingFixture stores valid JSON bodies and multi-value metadata.
func preparedRecordingFixture(tb testing.TB, d *Database, count int) string {
	tb.Helper()
	id := uuid.NewString()
	store := d.NewRecordingStore(zerolog.Nop())
	session := model.RecordingSession{
		ID: id, SchemaVersion: 1, CreatedAt: time.Now().UTC(),
		Target: model.TargetInfo{Scheme: "http", Host: id + ".prepared.invalid", Port: 80, Path: "/benchmark"},
	}
	body := base64.StdEncoding.EncodeToString([]byte(`{"id":1,"padding":"` + strings.Repeat("x", 4096) + `"}`))
	for i := 0; i < count; i++ {
		session.Entries = append(session.Entries, model.Exchange{
			RequestID: fmt.Sprint(i), StartedAt: time.Now().UTC(), DurationMs: int64(i + 1),
			Request: model.RequestData{
				Method: "POST", Path: "/benchmark", BodyB64: body,
				Headers:     map[string][]string{"Content-Type": {"application/json"}},
				SchemaHints: []model.ParameterHint{{Name: "id", Location: "body", Type: "integer", Required: true}},
			},
			Response: model.ResponseData{Status: 200, Headers: map[string][]string{"X-Test": {"a", "b"}}, BodyB64: "e30="},
		})
	}
	if _, err := store.Upsert(context.Background(), session); err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(func() {
		if _, err := d.DB.ExecContext(context.Background(), `DELETE FROM recordings WHERE id=$1`, id); err != nil {
			tb.Error(err)
		}
	})
	return id
}

// BenchmarkPreparedReads measures full decoding with the same pool and fixtures.
func BenchmarkPreparedReads(b *testing.B) {
	fixture := newFindingReadFixture(b, 10000)
	d := fixture.db
	ctx := context.Background()
	logger := zerolog.Nop()
	fs, rs := NewFindingStore(d.DB, logger), NewRecordingStore(d.DB, logger)

	// Include a small record and a larger sequence with bodies and schema hints.
	ids := make(map[int]string)
	for _, count := range []int{1, 16} {
		ids[count] = preparedRecordingFixture(b, d, count)
	}

	// Use the same database factories as the application runtime.
	preparedFS, preparedRS := d.NewFindingStore(logger), d.NewRecordingStore(logger)

	// Verify both paths return the same model before measuring them.
	for _, count := range []int{1, 16} {
		plain, err := rs.GetByID(ctx, ids[count], true, 1024)
		if err != nil {
			b.Fatal(err)
		}
		prepared, err := preparedRS.GetByID(ctx, ids[count], true, 1024)
		if err != nil || !reflect.DeepEqual(plain, prepared) {
			b.Fatal("prepared recording changed decoding", err)
		}
	}

	// Keep hit/miss and payload costs separate instead of timing only raw SQL.
	for _, mode := range []string{"plain", "prepared"} {
		for _, hit := range []bool{true, false} {
			b.Run(fmt.Sprintf("signature_%t/%s", hit, mode), func(b *testing.B) {
				value := fixture.signature
				if !hit {
					value = "absent"
				}
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					var found bool
					var err error
					if mode == "plain" {
						found, err = fs.ExistsBySignature(ctx, fixture.campaignIDs[9], value)
					} else {
						found, err = preparedFS.ExistsBySignature(ctx, fixture.campaignIDs[9], value)
					}
					if err != nil || found != hit {
						b.Fatalf("signature result=%v: %v", found, err)
					}
				}
			})
		}
		for _, tc := range []struct {
			name, id string
			entries  bool
		}{
			{name: "recording_header", id: ids[1]},
			{name: "recording_missing", id: uuid.NewString()},
			{name: "recording_1entry", id: ids[1], entries: true},
			{name: "recording_16entries", id: ids[16], entries: true},
		} {
			b.Run(tc.name+"/"+mode, func(b *testing.B) {
				b.ReportAllocs()
				for i := 0; i < b.N; i++ {
					var err error
					if mode == "plain" {
						_, err = rs.GetByID(ctx, tc.id, tc.entries, 1024)
					} else {
						_, err = preparedRS.GetByID(ctx, tc.id, tc.entries, 1024)
					}
					if err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
