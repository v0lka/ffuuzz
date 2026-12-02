package corpus

import (
	"context"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
	"testing"
)

// The same capture can be a basket or a scenario only after an explicit decision.
func TestRecordingKindsControlSnapshot(t *testing.T) {
	for _, kind := range []model.RecordingKind{model.RecordingIndependent, model.RecordingScenario, model.RecordingUnclassified} {
		t.Run(string(kind), func(t *testing.T) {
			session := model.RecordingSession{ID: "recording", Kind: kind, Entries: []model.Exchange{
				{RequestID: "login", Request: model.RequestData{Method: "POST", Path: "/login"}},
				{RequestID: "cart", Request: model.RequestData{Method: "POST", Path: "/cart"}},
			}}
			manager := NewManager(&mockRecordingReader{sessions: map[string]*model.RecordingSession{"recording": &session}},
				zerolog.Nop())
			snapshot, err := manager.OpenSource(context.Background(), []string{"recording"}, nil)
			if kind == model.RecordingUnclassified {
				if err == nil || snapshot != nil {
					t.Fatal("ambiguous legacy recording was accepted")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = snapshot.Close() }()
			wantSeeds, wantExchanges := 1, 2
			if kind == model.RecordingIndependent {
				wantSeeds, wantExchanges = 2, 1
			}
			if len(snapshot.Index()) != wantSeeds {
				t.Fatal("seed expansion differs", snapshot.Index())
			}
			for i := range snapshot.Index() {
				stored, release, err := snapshot.Borrow(context.Background(), i)
				if err != nil {
					t.Fatal(err)
				}
				if stored.ID != "recording" || len(stored.Entries) != wantExchanges {
					t.Fatal("replay context changed", stored)
				}
				if stored.Entries[0].RequestID != session.Entries[i].RequestID {
					t.Fatal("exchange order changed")
				}
				release()
			}
		})
	}
}
