package cli

import (
	"context"
	"errors"
	"os"
	"time"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/config"
	"ffuuzz/internal/db"
	"ffuuzz/internal/logging"
	"github.com/rs/zerolog"
)

// Prepare private artifact storage and recover deletions before rebuilding its budget.
func prepareArtifactStorage(ctx context.Context, cfg *config.Config, database *db.Database, logger zerolog.Logger) (*artifactio.Budget, error) {
	storageCtx, storageCancel := context.WithTimeout(ctx, 10*time.Second)
	storageErr := database.ConfigureStorage(storageCtx, cfg.Storage)
	storageCancel()
	if storageErr != nil {
		logger.Error().Err(logging.ErrorForLog(storageErr)).Msg("storage budgets unavailable")
		return nil, errors.New("application initialization failed")
	}
	if err := os.MkdirAll(cfg.ArtifactDir, 0700); err != nil {
		logger.Error().Err(logging.ErrorForLog(err)).Msg("artifact directory unavailable")
		return nil, errors.New("application initialization failed")
	}
	if err := os.Chmod(cfg.ArtifactDir, 0o700); err != nil {
		return nil, errors.New("failed to restrict artifact directory permissions")
	}
	if err := artifactio.CleanupTemporaryContext(ctx, cfg.ArtifactDir); err != nil {
		logger.Error().Err(logging.ErrorForLog(err)).Msg("artifact staging cleanup failed")
		return nil, errors.New("application initialization failed")
	}
	// Finish committed deletions before rebuilding physical quotas or serving data.
	if _, err := database.CollectArtifactDeletions(ctx, cfg.ArtifactDir); err != nil {
		logger.Error().Err(logging.ErrorForLog(err)).Msg("pending artifact deletion recovery failed")
		return nil, errors.New("application initialization failed")
	}
	artifactBudget, err := artifactio.NewBudgetContext(ctx, cfg.ArtifactDir, cfg.Storage.ArtifactBytes, cfg.Storage.ArtifactFiles)
	if err != nil {
		logger.Error().Err(logging.ErrorForLog(err)).Msg("artifact budget initialization failed")
		return nil, errors.New("application initialization failed")
	}

	return artifactBudget, nil
}
