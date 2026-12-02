package cli

import (
	"context"
	"time"

	"ffuuzz/internal/logging"
	"github.com/rs/zerolog"
)

// Expiration never depends on a browser remaining open or a maintenance command.
func runInputRetention(ctx context.Context, store interface{ PurgeExpiredRunInputs(context.Context) error }, logger zerolog.Logger) {
	ticker := time.NewTicker(time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cleanup, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := store.PurgeExpiredRunInputs(cleanup)
			cancel()
			if err != nil && ctx.Err() == nil {
				logger.Warn().Err(logging.ErrorForLog(err)).Msg("expired run input cleanup failed")
			}
		}
	}
}
