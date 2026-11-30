package cli

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"sync"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"ffuuzz/internal/api"
	"ffuuzz/internal/logging"
	"ffuuzz/internal/mcp"
	"ffuuzz/internal/metrics"
	"ffuuzz/internal/operations"
	"ffuuzz/internal/privatetemp"
	"ffuuzz/internal/settings"
)

// Bind adapters last; construction still does not start their listeners.
func (b *runtimeBuilder) prepareTransports(ctx context.Context, apiTLS *tls.Config, webFS fs.FS, ops *operations.Service, stdio bool, output io.Writer) error {
	cfg, logger := b.cfg, b.logger
	components := &b.components
	database, recordingStore, campaignStore := b.storage.database, b.storage.recordings, b.storage.campaigns
	findingStore, baselineRepository := b.storage.findings, b.storage.baselines
	rec, build := b.execution.recorder, b.execution.build
	mcpServer := mcp.New(ops)
	var mcpHTTP http.Handler
	if cfg.MCPToken != "" {
		mcpHTTP = mcpServer.HTTP(cfg.MCPToken, cfg.MCPOrigins)
	}
	// Precomputed dashboard counts are explicit, timestamped and disabled by default.
	var dashboard api.DashboardSummaryReader
	if cfg.ReadScaling.DashboardRefresh > 0 {
		refreshCtx, refreshCancel := context.WithTimeout(ctx, 20*time.Second)
		refreshErr := database.RefreshDashboard(refreshCtx)
		refreshCancel()
		if refreshErr != nil {
			logger.Error().Err(logging.ErrorForLog(refreshErr)).Msg("dashboard summary initialization failed")
			return errors.New("application initialization failed")
		}
		dashboard = database
	}
	// Keep task recovery and resource cleanup constructed even while public
	// admission is disabled. Only an explicit startup opt-in exposes commands.
	var autopilotWorkspace api.AutopilotWorkspace
	if cfg.AutopilotEnabled {
		autopilotWorkspace = b.execution.autopilotWorkspace
	}
	settingsPath := ".env"
	if b.desktop != nil {
		settingsPath = b.desktop.settingsPath
	}
	apiSrv, err := api.NewServer(api.ServerConfig{TLS: apiTLS, Build: build,
		Addr:           cfg.APIAddress,
		Exports:        privatetemp.NewPool(4, 256<<20, 64<<20),
		Recordings:     recordingStore,
		Campaigns:      campaignStore,
		Findings:       findingStore,
		Baselines:      baselineRepository,
		Health:         database,
		WebFS:          webFS,
		Logger:         logger,
		Settings:       settings.New(settingsPath, cfg),
		LocalModel:     b.execution.localModel,
		EmbeddingModel: b.execution.embeddingModel,
		Operations:     ops,
		Autopilot:      autopilotWorkspace,
		MCPHandler:     mcpHTTP,
		APIToken:       cfg.APIToken,
		APIOrigins:     cfg.APIOrigins,
		Desktop:        b.desktop != nil,
		Dashboard:      dashboard,
		Capture:        rec,
		Metrics:        metrics.RegistryWithCorpus(recordingStore, database),
	})
	if err != nil {
		logger.Error().Err(logging.ErrorForLog(err)).Msg("API initialization failed")
		return errors.New("application initialization failed")
	}

	components.API = apiSrv
	if b.desktop != nil {
		b.desktop.api = apiSrv
		components.API = boundDesktopAPI{Server: apiSrv, listener: b.desktop.listener}
	}

	// Expired sensitive inputs are removed before serving and periodically thereafter.
	if err := campaignStore.PurgeExpiredRunInputs(ctx); err != nil {
		return err
	}
	// Background tasks receive the runtime context when execution starts.
	components.Refresh = func(ctx context.Context) {
		var refresh sync.WaitGroup
		if cfg.ReadScaling.DashboardRefresh > 0 {
			refresh.Add(1)
			go func() { defer refresh.Done(); _ = database.RunDashboardRefresh(ctx, cfg.ReadScaling.DashboardRefresh) }()
		}
		// Retention remains active when public autopilot admission is disabled.
		refresh.Add(1)
		go func() { defer refresh.Done(); runAutopilotRetention(ctx, b.execution.autopilotTasks, logger) }()
		runInputRetention(ctx, campaignStore, logger)
		refresh.Wait()
	}
	components.Group = func(ctx context.Context) {
		runFindingGroupingLoop(ctx, findingStore, 15*time.Second, logger)
	}
	if stdio {
		components.Protocol = func(ctx context.Context) error {
			return mcpServer.SDK.Run(ctx, &sdk.IOTransport{Reader: os.Stdin, Writer: protocolWriter{output}, MaxLineLength: operations.MaxImportBytes + (1 << 20)})
		}
	}
	return nil
}
