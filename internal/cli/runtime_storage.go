package cli

import (
	"context"
	"errors"
	"time"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/db"
	"ffuuzz/internal/logging"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

// The full runtime requires these capabilities even though smaller application
// profiles may omit them. Missing methods fail compilation, before any listener.
var (
	_ interface {
		operations.RecordingCatalog
		operations.RecordingEntryReader
		GetTreePage(context.Context, int, int) ([]model.TreeEntry, error)
		Preview(context.Context, string, int) (*model.RecordingSession, error)
		CURLExchanges(context.Context, string, string, int) ([]model.Exchange, error)
		SetKind(context.Context, string, model.RecordingKind) (*model.RecordingSession, error)
		Count(context.Context) (int64, error)
	} = (*db.RecordingStore)(nil)
	_ interface {
		operations.CampaignEditor
		operations.CampaignFilterCreator
		Count(context.Context, string) (int64, error)
	} = (*db.CampaignStore)(nil)
	_ interface {
		Count(context.Context) (int64, error)
		CountAnalysis(context.Context, string) (int64, int64, error)
		ListTimeline(context.Context, string, int, int) ([]model.FindingTimelineItem, error)
		NotificationCounts(context.Context, string) (*model.CampaignNotifications, error)
	} = (*db.FindingStore)(nil)
)

type runtimeStorage struct {
	database   *db.Database
	recordings *db.RecordingStore
	campaigns  *db.CampaignStore
	findings   *db.FindingStore
	artifacts  *db.ArtifactStore
	baselines  *corpus.BaselineRepository
	operations *db.OperationStore
	learning   *db.LearningStore
	analysis   *db.AnalysisJobStore
	reports    *db.LLMReportStore
}

// Open storage and register its owner before any later stage can fail.
func (b *runtimeBuilder) openStorage(ctx context.Context) error {
	cfg, logger := b.cfg, b.logger
	components := &b.components
	database, err := db.OpenRuntimeContext(ctx, cfg.DatabaseURI, logger, cfg.DatabasePool)
	if err != nil {
		if errors.Is(err, db.ErrRuntimeOwned) {
			logger.Error().Msg("another FFUUZZ runtime already owns this database; use its HTTP MCP endpoint")
		} else {
			logger.Error().Err(err).Msg("database startup failed")
		}
		return errors.New("application initialization failed")
	}
	components.Database = database
	components.Ownership = database.CheckOwnership
	// Optional replicas may offload reads only after the primary WAL watermark.
	replicaCtx, replicaCancel := context.WithTimeout(ctx, 10*time.Second)
	replicaErr := database.ConfigureReadReplica(replicaCtx, cfg.ReadScaling.ReplicaURI, cfg.DatabasePool)
	replicaCancel()
	if replicaErr != nil {
		logger.Error().Err(logging.ErrorForLog(replicaErr)).Msg("read replica initialization failed")
		return errors.New("application initialization failed")
	}

	// Share the database-owned prepared reads across REST, MCP and the engine.
	recordingStore := database.NewRecordingStore(logger)
	campaignStore := db.NewCampaignStore(database.DB, logger)
	findingStore := database.NewFindingStore(logger)
	artifactStore := db.NewArtifactStore(database.DB, logger)
	baselineRepository := corpus.NewBaselineRepository(db.NewBaselineStore(database.DB), 256)
	b.storage = runtimeStorage{database: database, recordings: recordingStore, campaigns: campaignStore, findings: findingStore, artifacts: artifactStore, baselines: baselineRepository}
	return nil
}

// Reconcile accepted histories before exposing any listener.
func (b *runtimeBuilder) recoverHistory(ctx context.Context) error {
	logger := b.logger
	database, artifactStore, findingStore := b.storage.database, b.storage.artifacts, b.storage.findings
	operationStore := database.NewOperationStore()
	learningStore := db.NewLearningStore(database.DB)
	analysisJobs := db.NewAnalysisJobStore(database.DB)
	// Interrupted report calls are recorded, never automatically replayed.
	llmReports := db.NewLLMReportStore(database.DB)
	if err := llmReports.Recover(ctx); err != nil {
		logger.Error().Err(logging.ErrorForLog(err)).Msg("LLM report recovery failed")
		return errors.New("application initialization failed")
	}
	if err := analysisJobs.RecoverBatches(ctx); err != nil {
		logger.Error().Err(logging.ErrorForLog(err)).Msg("batch analysis recovery failed")
		return errors.New("application initialization failed")
	}
	if err := learningStore.Recover(ctx); err != nil {
		logger.Error().Err(logging.ErrorForLog(err)).Msg("analysis history recovery failed")
		return errors.New("application initialization failed")
	}
	if err := operationStore.Recover(ctx); err != nil {
		logger.Error().Err(logging.ErrorForLog(err)).Msg("operation recovery failed")
		return errors.New("application initialization failed")
	}

	recoveryCtx, recoveryCancel := context.WithTimeout(ctx, 30*time.Second)
	recoveryErr := artifactStore.Recover(recoveryCtx, b.cfg.ArtifactDir)
	if recoveryErr == nil {
		recoveryErr = findingStore.RecoverReproductions(recoveryCtx)
	}
	recoveryCancel()
	if recoveryErr != nil {
		logger.Error().Err(logging.ErrorForLog(recoveryErr)).Msg("artifact recovery failed")
		return errors.New("application initialization failed")
	}
	b.storage.operations, b.storage.learning = operationStore, learningStore
	b.storage.analysis, b.storage.reports = analysisJobs, llmReports
	return nil
}
