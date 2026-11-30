package operations

import (
	"context"
	"encoding/json"
	"io"

	"ffuuzz/internal/model"
)

// The store emits contiguous recordings in export order, with one exchange per
// visit. Neither an entire session nor the whole corpus is retained in memory.
func (s *RecordingService) WriteRecordingsExport(ctx context.Context, out io.Writer, in RecordingFilterInput) error {
	filter, err := in.Prepare()
	if err != nil {
		return err
	}
	catalog, err := s.recordingCatalog()
	if err != nil {
		return err
	}
	write := func(value string) error { _, err := io.WriteString(out, value); return err }
	if err := write(`{"sessions":[`); err != nil {
		return err
	}
	current := ""
	started, entries := false, false
	closeSession := func() error {
		if entries {
			if err := write("]"); err != nil {
				return err
			}
		}
		return write("}")
	}
	err = catalog.WalkExport(ctx, filter, func(session model.RecordingSession, exchange *model.Exchange) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !started || session.ID != current {
			if started {
				if err := closeSession(); err != nil {
					return err
				}
				if err := write(","); err != nil {
					return err
				}
			}
			session.Entries = nil
			data, err := json.Marshal(session)
			if err != nil {
				return err
			}
			if _, err := out.Write(data[:len(data)-1]); err != nil {
				return err
			}
			started, current, entries = true, session.ID, false
		}
		if exchange != nil {
			if entries {
				if err := write(","); err != nil {
					return err
				}
			} else {
				if err := write(`,"entries":[`); err != nil {
					return err
				}
				entries = true
			}
			data, err := json.Marshal(exchange)
			if err != nil {
				return err
			}
			_, err = out.Write(data)
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	if started {
		if err := closeSession(); err != nil {
			return err
		}
	}
	return write("]}")
}
