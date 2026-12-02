package operations

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

type importIdentityStore struct {
	RecordingStore
	ids []string
}

func (s *importIdentityStore) Upsert(_ context.Context, session model.RecordingSession) (bool, error) {
	s.ids = append(s.ids, session.ID)
	return true, nil
}

// Invalid identities cannot leave earlier rows stored, including prepared imports.
func TestImportIdentitiesAreValidatedBeforeEveryWrite(t *testing.T) {
	id := uuid.NewString()
	for _, tc := range []struct {
		name, second, code string
	}{
		{"invalid", "PRIVATE_INVALID_UUID", "INVALID_RECORDING"},
		{"missing", "", "INVALID_RECORDING"},
		{"case_alias", strings.ToUpper(id), "DUPLICATE_ID"},
		{"urn_alias", "urn:uuid:" + id, "DUPLICATE_ID"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := []model.RecordingSession{{ID: id}, {ID: tc.second}}
			data, _ := json.Marshal(map[string]any{"sessions": rows})
			store := &importIdentityStore{}
			s := NewEphemeral(Config{Recordings: store})
			defer func() { _ = s.Close(context.Background()) }()
			for _, call := range []func() error{
				func() error {
					_, _, err := PrepareImportContext(context.Background(), ImportInput{Format: "json", Data: string(data)})
					return err
				},
				func() error {
					_, err := s.Import(context.Background(), ImportInput{Format: "json", Data: string(data)})
					return err
				},
				func() error { _, err := s.ImportPrepared(context.Background(), rows, ImportResult{}); return err },
			} {
				err := call()
				if err == nil || PublicError(err).Code != tc.code || len(store.ids) != 0 || strings.Contains(err.Error(), "PRIVATE_INVALID_UUID") {
					t.Fatalf("invalid identity reached storage: %v, writes=%d", err, len(store.ids))
				}
			}
		})
	}
}

// Canonical metadata is owned by the import, while wire bytes and caller inputs stay intact.
func TestImportNormalizesUUIDsWithoutChangingCallerInput(t *testing.T) {
	id := uuid.NewString()
	rows := []model.RecordingSession{{ID: "urn:uuid:" + strings.ToUpper(id), Entries: []model.Exchange{{Request: model.RequestData{BodyB64: "AP8="}}}}}
	data, _ := json.Marshal(map[string]any{"sessions": rows})
	prepared, _, err := PrepareImportContext(context.Background(), ImportInput{Format: "json", Data: string(data)})
	if err != nil || prepared[0].ID != id || prepared[0].Entries[0].Request.BodyB64 != "AP8=" {
		t.Fatal("identity normalization damaged the recording", err)
	}
	store := &importIdentityStore{}
	s := NewEphemeral(Config{Recordings: store})
	defer func() { _ = s.Close(context.Background()) }()
	out, err := s.ImportPrepared(context.Background(), rows, ImportResult{})
	if err != nil || len(store.ids) != 1 || store.ids[0] != id || out.SessionIDs[0] != id || rows[0].ID == id {
		t.Fatal("canonical storage or caller ownership changed", out, err)
	}
}
