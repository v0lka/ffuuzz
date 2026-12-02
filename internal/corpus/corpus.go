// Package corpus loads seed recordings and computes baseline metrics for campaigns.
package corpus

import (
	"context"
	"fmt"

	"github.com/rs/zerolog"

	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/model"
)

// RecordingReader provides read access to recording sessions.
type RecordingReader interface {
	GetByID(ctx context.Context, id string, includeEntries bool, maxBodyBytes int) (*model.RecordingSession, error)
}

// StreamingRecordingReader emits a single immutable database snapshot in caller
// order, holding at most one complete session at a time on the client side.
type StreamingRecordingReader interface {
	VisitCorpusWithin(context.Context, []string, model.StorageLimits, func(model.RecordingSession) error) error
}

// Manager provides seed loading and baseline computation for campaigns.
type Manager struct {
	recordings RecordingReader
	limits     model.StorageLimits
	logger     zerolog.Logger
}

// NewManager creates a corpus Manager with a recording reader and logger.
func NewManager(recordings RecordingReader, logger zerolog.Logger) *Manager {
	return &Manager{recordings: recordings, logger: logger, limits: model.DefaultStorageLimits()}
}

// OpenSource consumes the run's frozen selection without reloading mutable campaign metadata.
func (m *Manager) OpenSource(ctx context.Context, recordingIDs []string, visit func(model.RecordingSession) error) (Source, error) {
	snapshot, err := m.openSelected(ctx, append([]string(nil), recordingIDs...), visit)
	if err != nil {
		return nil, err
	}
	return snapshot, nil
}

func (m *Manager) openSelected(ctx context.Context, recordingIDs []string, visit func(model.RecordingSession) error) (_ *Snapshot, err error) {
	snapshot, err := NewSnapshot(m.limits)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			_ = snapshot.Close()
		}
	}()
	appendSeed := func(session model.RecordingSession) error {
		if err := snapshot.Append(ctx, session); err != nil {
			return err
		}
		if visit != nil {
			return visit(session)
		}
		return nil
	}
	// Independent exchanges become separate cases before snapshotting or planning.
	consume := func(session model.RecordingSession) error {
		return visitSeeds(session, appendSeed)
	}
	if reader, ok := m.recordings.(StreamingRecordingReader); ok {
		err = reader.VisitCorpusWithin(ctx, recordingIDs, m.limits, consume)
	} else {
		for _, id := range recordingIDs {
			if err = ctx.Err(); err != nil {
				break
			}
			var session *model.RecordingSession
			session, err = m.recordings.GetByID(ctx, id, true, 0)
			if err != nil {
				break
			}
			if session == nil {
				m.logger.Warn().Str("recording_id", id).Msg("recording not found, skipping")
				continue
			}
			if err = consume(*session); err != nil {
				break
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("snapshot corpus: %w", err)
	}
	snapshot.Seal()
	return snapshot, nil
}

// RecordedStatuses retains advisory status metadata only; fresh controls decide findings.
func RecordedStatuses(sessions []model.RecordingSession) map[string]int {
	statuses := make(map[string]int)
	for _, session := range sessions {
		for _, ex := range session.Entries {
			statuses[endpoint.KeyFromExchange(ex).String()] = ex.Response.Status
		}
	}
	return statuses
}

func (m *Manager) SetLimits(l model.StorageLimits) { m.limits = l }
