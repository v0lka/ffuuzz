package corpus

import (
	"context"
	"testing"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

// Loading accepted inputs must not consult the campaign's possibly newer selection.
func TestOpenSourceUsesAcceptedSelectionWithoutCampaignReader(t *testing.T) {
	session := &model.RecordingSession{ID: "accepted", Kind: model.RecordingIndependent,
		Entries: []model.Exchange{{RequestID: "first"}, {RequestID: "second"}}}
	manager := NewManager(&mockRecordingReader{sessions: map[string]*model.RecordingSession{"accepted": session}}, zerolog.Nop())
	source, err := manager.OpenSource(context.Background(), []string{"accepted"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.Close() }()
	if len(source.Index()) != 2 {
		t.Fatal("independent inputs were not separated", source.Index())
	}
	for i, want := range []string{"first", "second"} {
		got, release, err := source.Borrow(context.Background(), i)
		if err != nil {
			t.Fatal(err)
		}
		if got.ID != "accepted" || len(got.Entries) != 1 || got.Entries[0].RequestID != want {
			t.Fatal(got)
		}
		release()
	}
}
