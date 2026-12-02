package corpus

import (
	"ffuuzz/internal/model"
	"fmt"
)

// visitSeeds prevents endpoint catalogues from becoming implicit replay sessions.
func visitSeeds(session model.RecordingSession, consume func(model.RecordingSession) error) error {
	if session.Kind == model.RecordingUnclassified {
		return fmt.Errorf("recording %s needs an explicit independent/scenario choice", session.ID)
	}
	if session.Kind != "" && !session.Kind.Valid() {
		return fmt.Errorf("recording %s has an invalid kind", session.ID)
	}
	// Empty kind is retained only for old in-process explicit scenario callers.
	if session.Kind != model.RecordingIndependent {
		return consume(session)
	}
	for _, exchange := range session.Entries {
		seed := session
		seed.Entries = []model.Exchange{exchange}
		seed.EntryCount = 1
		if err := consume(seed); err != nil {
			return err
		}
	}
	return nil
}
