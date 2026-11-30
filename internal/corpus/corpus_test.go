package corpus

import (
	"context"
	"errors"
	"testing"

	"github.com/rs/zerolog"

	"ffuuzz/internal/model"
)

type mockRecordingReader struct {
	sessions map[string]*model.RecordingSession
	err      error
}

func (m *mockRecordingReader) GetByID(_ context.Context, id string, _ bool, _ int) (*model.RecordingSession, error) {
	if m.err != nil {
		return nil, m.err
	}
	sess, ok := m.sessions[id]
	if !ok {
		return nil, nil
	}
	return sess, nil
}

func TestNewManager(t *testing.T) {
	m := NewManager(nil, zerolog.Nop())
	if m == nil {
		t.Fatal("expected non-nil Manager")
	}
}

// Multi-step scenarios retain each request's own advisory endpoint status.
func TestRecordedStatusesUseExchangePaths(t *testing.T) {
	sessions := []model.RecordingSession{{Target: model.TargetInfo{Path: "/checkout"}, Entries: []model.Exchange{
		{Request: model.RequestData{Method: "GET", Path: "/login"}, Response: model.ResponseData{Status: 200}},
		{Request: model.RequestData{Method: "POST", Path: "/checkout"}, Response: model.ResponseData{Status: 201}},
	}}}
	statuses := RecordedStatuses(sessions)
	if len(statuses) != 2 || statuses["GET|/login"] != 200 || statuses["POST|/checkout"] != 201 {
		t.Fatal(statuses)
	}
	if _, ok := statuses["GET|/checkout"]; ok {
		t.Fatal("session path replaced request path")
	}
	if len(RecordedStatuses(nil)) != 0 {
		t.Fatal("empty corpus is not empty")
	}
}

// Frozen selections cover ordering, missing rows, empty inputs and read failures.
func TestOpenSourceSelectionAndStorageErrors(t *testing.T) {
	first := &model.RecordingSession{ID: "first", Entries: []model.Exchange{{RequestID: "r1"}}}
	second := &model.RecordingSession{ID: "second", Entries: []model.Exchange{{RequestID: "r2"}}}
	cause := errors.New("recording read failed")
	for _, tt := range []struct {
		name    string
		ids     []string
		readErr error
		want    []string
	}{
		{"ordered", []string{"second", "first"}, nil, []string{"second", "first"}},
		{"missing", []string{"missing", "first"}, nil, []string{"first"}},
		{"empty", nil, nil, nil},
		{"failed", []string{"first"}, cause, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := NewManager(&mockRecordingReader{sessions: map[string]*model.RecordingSession{"first": first, "second": second}, err: tt.readErr}, zerolog.Nop())
			source, err := m.OpenSource(context.Background(), tt.ids, nil)
			if tt.readErr != nil {
				if !errors.Is(err, cause) || source != nil {
					t.Fatal(source, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := source.Close(); err != nil {
					t.Error(err)
				}
			}()
			if len(source.Index()) != len(tt.want) {
				t.Fatal(source.Index())
			}
			for i, want := range tt.want {
				stored, release, err := source.Borrow(context.Background(), i)
				if err != nil || stored.ID != want || len(stored.Entries) != 1 {
					t.Fatal(stored, err)
				}
				release()
			}
		})
	}
}
