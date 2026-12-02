package operations

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

type importValidationStore struct {
	RecordingStore
	writes int
}

func (s *importValidationStore) Upsert(context.Context, model.RecordingSession) (bool, error) {
	s.writes++
	return true, nil
}

// A bad final row must not leave earlier valid rows partially imported.
func TestImportRejectsCorruptWireDataBeforeAnyWrites(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*model.RecordingSession)
	}{
		{"negative_port", func(s *model.RecordingSession) { s.Target.Port = -1 }},
		{"overflow_port", func(s *model.RecordingSession) { s.Target.Port = 65536 }},
		{"method_whitespace", func(s *model.RecordingSession) { s.Entries[0].Request.Method = "BAD METHOD" }},
		{"method_control", func(s *model.RecordingSession) { s.Entries[0].Request.Method = "GET\r\nPRIVATE_CANARY" }},
		{"request_base64", func(s *model.RecordingSession) { s.Entries[0].Request.BodyB64 = "PRIVATE_CANARY!" }},
		{"response_base64", func(s *model.RecordingSession) { s.Entries[0].Response.BodyB64 = "PRIVATE_CANARY!" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := model.RecordingSession{ID: uuid.NewString(), Entries: []model.Exchange{{Request: model.RequestData{Method: "POST", BodyB64: "e30="}}}}
			tc.edit(&bad)
			rows := []model.RecordingSession{{ID: uuid.NewString()}, bad}
			data, _ := json.Marshal(map[string]any{"sessions": rows})
			store := &importValidationStore{}
			service := NewEphemeral(Config{Recordings: store})
			defer func() { _ = service.Close(context.Background()) }()
			for _, call := range []func() error{
				func() error {
					_, err := service.Import(context.Background(), ImportInput{Format: "json", Data: string(data)})
					return err
				},
				func() error { _, err := service.ImportPrepared(context.Background(), rows, ImportResult{}); return err },
			} {
				err := call()
				if err == nil || PublicError(err).Code != "INVALID_RECORDING" || strings.Contains(err.Error(), "PRIVATE_CANARY") || store.writes != 0 {
					t.Fatal("corrupt input was accepted, exposed or partially stored", err, store.writes)
				}
			}
		})
	}
}

// Custom method tokens, binary bodies and empty legacy metadata are supported.
func TestImportPreservesValidUnusualRecordingData(t *testing.T) {
	rows := []model.RecordingSession{{ID: uuid.NewString()}, {ID: uuid.NewString(), Target: model.TargetInfo{Port: 65535}, Entries: []model.Exchange{{Request: model.RequestData{Method: "CUSTOM-METHOD", BodyB64: "AP8=", HTTP1Framing: "custom-probe"}, Response: model.ResponseData{BodyB64: "AP8="}}}}}
	store := &importValidationStore{}
	service := NewEphemeral(Config{Recordings: store})
	defer func() { _ = service.Close(context.Background()) }()
	out, err := service.ImportPrepared(context.Background(), rows, ImportResult{})
	if err != nil || out.Imported != 2 || store.writes != 2 {
		t.Fatal(out, err, store.writes)
	}
}
