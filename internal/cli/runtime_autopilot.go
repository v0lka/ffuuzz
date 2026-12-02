package cli

import (
	"context"
	"errors"
	"time"

	"github.com/rs/zerolog"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/config"
	"ffuuzz/internal/db"
	"ffuuzz/internal/operations"
)

var _ contract.Store = (*db.AutopilotStore)(nil)
var _ contract.BudgetStore = (*db.AutopilotStore)(nil)
var _ contract.AttemptStore = (*db.AutopilotStore)(nil)

const (
	autopilotRetentionInterval = time.Minute
	autopilotRetentionTimeout  = 10 * time.Second
	autopilotRetentionBatch    = 100
)

type autopilotCompactor interface {
	Compact(context.Context, time.Time, int) (int, error)
}

// The task runtime participates in shutdown without exposing commands or
// starting role/model/target execution. Recovery finishes before listeners.
func (b *runtimeBuilder) prepareAutopilot(ctx context.Context) error {
	if _, err := roles.LoadProfiles(); err != nil {
		return errors.New("autopilot profiles are invalid")
	}
	service, err := autopilot.New(b.storage.database.NewAutopilotStore(), b.storage.database.CheckOwnership)
	if err != nil {
		return errors.New("autopilot initialization failed")
	}
	b.components.Autopilot = service
	b.execution.autopilotTasks = service
	if err := service.Recover(ctx); err != nil {
		return b.autopilotRecoveryError(errors.Join(ctx.Err(), err))
	}
	// Reclaim one eligible batch; backlog never extends startup indefinitely.
	compactAutopilotSnapshots(ctx, service, b.logger)
	return ctx.Err()
}

// Classify startup failures without rendering private dependency errors.
func (b *runtimeBuilder) autopilotRecoveryError(err error) error {
	b.logger.Error().Str("component", "autopilot").Str("stage", "recovery").
		Str("category", autopilotErrorCategory(err)).Msg("autopilot recovery failed")
	return errors.New("application initialization failed")
}

// Context failures can also carry the ownership-check sentinel.
func autopilotErrorCategory(err error) string {
	switch {
	case errors.Is(err, context.Canceled):
		return "CANCELED"
	case errors.Is(err, context.DeadlineExceeded):
		return "TIMEOUT"
	case errors.Is(err, contract.ErrOwnership):
		return "OWNERSHIP_UNAVAILABLE"
	case errors.Is(err, contract.ErrLimit):
		return "LIMIT"
	}
	return "FAILED"
}

// Best-effort reclamation logs only fixed diagnostic categories.
func compactAutopilotSnapshots(ctx context.Context, service autopilotCompactor, logger zerolog.Logger) {
	if ctx.Err() != nil {
		return
	}
	batch, cancel := context.WithTimeout(ctx, autopilotRetentionTimeout)
	defer cancel()
	if _, err := service.Compact(batch, time.Now().UTC(), autopilotRetentionBatch); err != nil && ctx.Err() == nil {
		logger.Warn().Str("component", "autopilot").Str("stage", "snapshot_compaction").
			Str("category", autopilotErrorCategory(errors.Join(batch.Err(), err))).Msg("autopilot snapshot compaction failed")
	}
}

// Runtime cancellation stops both the ticker and an admitted compaction call.
func runAutopilotRetention(ctx context.Context, service autopilotCompactor, logger zerolog.Logger) {
	ticker := time.NewTicker(autopilotRetentionInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			compactAutopilotSnapshots(ctx, service, logger)
		}
	}
}

// Application operations are constructed after recovery and before listeners.
func (b *runtimeBuilder) prepareAutopilotPlanner(ops *operations.Service) error {
	service := b.execution.autopilotTasks
	if service == nil || ops == nil || ops.FindingService == nil {
		return errors.New("autopilot capability initialization failed")
	}
	ports, err := autopilotRolePorts(service, ops, b.storage.campaigns)
	if err != nil {
		return errors.New("autopilot capability initialization failed")
	}
	contextFallback := b.cfg.LLM.ContextTokens
	if contextFallback == 0 {
		contextFallback = config.DefaultConfig().LLM.ContextTokens
	}
	planner, err := autopilotPlanner(service, b.execution.backends, autopilot.PlannerOptions{ContextTokens: contextFallback}, ports)
	if err != nil {
		return errors.New("autopilot planner initialization failed")
	}
	reportCapture, err := autopilotReportCapturePorts(service, ops, b.storage.campaigns, b.storage.campaigns)
	if err != nil {
		return errors.New("autopilot report initialization failed")
	}
	workspace, err := autopilot.NewWorkspace(service, planner, autopilotInputImporter(service, b.storage.recordings), reportCapture)
	if err != nil {
		return errors.New("autopilot workspace initialization failed")
	}
	b.execution.autopilotWorkspace = workspace
	return nil
}
