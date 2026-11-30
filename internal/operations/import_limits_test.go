package operations

import (
	"context"
	"encoding/json"
	"testing"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

func TestEveryImportPathValidatesSelectionBeforeStorage(t *testing.T) {
	for _, duplicate := range []bool{false, true} {
		count := 10001
		want := "IMPORT_LIMIT"
		if duplicate {
			count = 2
			want = "DUPLICATE_ID"
		}
		rows := make([]model.RecordingSession, count)
		for i := range rows {
			rows[i].ID = uuid.NewString()
		}
		if duplicate {
			rows[1].ID = rows[0].ID
		}
		data, _ := json.Marshal(map[string]any{"sessions": rows})
		input := ImportInput{Format: "json", Data: string(data)}
		_, _, err := PrepareImportContext(context.Background(), input)
		if PublicError(err).Code != want {
			t.Fatal(want, err)
		}
		// No store is configured: validation must still run before checking storage.
		service := NewEphemeral(Config{})
		for _, call := range []func() error{
			func() error { _, err := service.Import(context.Background(), input); return err },
			func() error { _, err := service.ImportPrepared(context.Background(), rows, ImportResult{}); return err },
		} {
			if err := call(); PublicError(err).Code != want {
				t.Fatal(want, err)
			}
		}
		_ = service.Close(context.Background())
	}
}
func TestPreparedImportHonorsCanceledContextBeforeStorage(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	service := NewEphemeral(Config{})
	defer func() { _ = service.Close(context.Background()) }()
	if _, err := service.ImportPrepared(ctx, []model.RecordingSession{{ID: "one"}}, ImportResult{}); err != context.Canceled {
		t.Fatal(err)
	}
}
