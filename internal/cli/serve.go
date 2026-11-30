package cli

import (
	"context"
	"crypto/tls"
	"errors"
	"flag"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/rs/zerolog"

	"ffuuzz/internal/app"
	"ffuuzz/internal/config"
	"ffuuzz/internal/engine"
	"ffuuzz/internal/localdb"
	"ffuuzz/internal/logging"
	"ffuuzz/internal/mitm"
	"ffuuzz/web"
)

// runtimeBuilder owns partial construction until Runtime takes over.
type runtimeBuilder struct {
	cfg        *config.Config
	logger     zerolog.Logger
	components app.Components
	storage    runtimeStorage
	execution  runtimeExecution
	desktop    *desktopRuntime
}

// Closing a protocol session must not close the application's stdout writer.
type protocolWriter struct{ io.Writer }

func (protocolWriter) Close() error { return nil }

// Pollable stdout pipes support deadlines; buffers and regular files may not.
func (w protocolWriter) Write(data []byte) (int, error) {
	if timed, ok := w.Writer.(interface{ SetWriteDeadline(time.Time) error }); ok {
		if err := timed.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil && !errors.Is(err, os.ErrNoDeadline) {
			return 0, err
		}
		defer func() { _ = timed.SetWriteDeadline(time.Time{}) }()
	}
	return w.Writer.Write(data)
}

func (c *CLI) runServe(args []string) int {
	return c.runApplication(args, false)
}

// Both entry points share construction and hand lifetime ownership to Runtime.
func (c *CLI) runApplication(args []string, stdio bool) int {
	logger := logging.New(c.stderr)
	cfg, err := config.Load(args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		logger.Error().Err(err).Msg("config load error")
		return 1
	}
	// Signals cancel initialization as well as the running application.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	runtime, err := c.buildRuntime(ctx, cfg, logger, stdio)
	if err != nil {
		logger.Error().Err(err).Msg("application initialization failed")
		return 1
	}
	logger.Info().Str("proxy", cfg.ProxyAddress).Str("api", cfg.APIAddress).
		Str("db", sanitizeDSN(cfg.DatabaseURI)).Str("artifacts", cfg.ArtifactDir).
		Msg("ffuuzz initialized")
	if err := runtime.Run(ctx); err != nil {
		logger.Error().Err(err).Msg("application stopped with errors")
		return 1
	}
	logger.Info().Msg("shutdown complete")
	return 0
}

// Keep concrete dependency wiring in CLI; Runtime receives only lifecycle ports.
func (c *CLI) buildRuntime(ctx context.Context, cfg *config.Config, logger zerolog.Logger, stdio bool) (*app.Runtime, error) {
	return c.assembleRuntime(ctx, cfg, logger, stdio, nil)
}

// Desktop selects infrastructure while sharing every application construction stage.
func (c *CLI) assembleRuntime(ctx context.Context, cfg *config.Config, logger zerolog.Logger, stdio bool, desktop *desktopRuntime) (_ *app.Runtime, constructionErr error) {
	// Bound construction and every recovery call without tying the runtime to it.
	ctx, cancelStartup := context.WithTimeout(ctx, 3*time.Minute)
	defer cancelStartup()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	b := runtimeBuilder{cfg: cfg, logger: logger, desktop: desktop}
	components := &b.components
	components.OnShutdownProgress = shutdownProgressLogger(logger)
	if desktop != nil {
		components.DatabaseProcess = desktop.database
	}
	transferred := false
	// Every early return releases created resources, including unstarted servers.
	defer func() {
		if !transferred {
			cleanup, stop := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
			defer stop()
			if err := app.Cleanup(cleanup, *components); err != nil {
				logger.Error().Err(err).Msg("application startup cleanup failed")
				if desktop != nil {
					desktop.cleanupErr = err
					constructionErr = errors.Join(constructionErr, err)
				}
			}
		}
	}()

	if errs := config.ValidateSettings(cfg); len(errs) > 0 {
		return nil, errs[0]
	}
	var apiTLS *tls.Config
	if !stdio {
		if errs := config.ValidateListeners(cfg); len(errs) > 0 {
			return nil, errs[0]
		}
	}

	// Fail before opening PostgreSQL when direct network access lacks encryption.
	if !stdio {
		var tlsErr error
		apiTLS, tlsErr = config.LoadAPITLS(cfg.APIAddress, cfg.APITLSCert, cfg.APITLSKey)
		if tlsErr != nil {
			return nil, tlsErr
		}
	}

	// Preserve explicit stage order and fail through the same partial cleanup owner.
	if desktop != nil {
		dsn, err := desktop.database.Start(ctx)
		if err != nil {
			desktop.startupCode = localdb.Code(err)
			return nil, err
		}
		cfg.DatabaseURI = dsn
		desktop.send(desktopEvent{Type: "stage", Stage: "application"})
	}
	for _, prepare := range []func(context.Context) error{b.openStorage, b.prepareEngine, b.recoverHistory, b.prepareAutopilot, b.prepareCapture} {
		if err := prepare(ctx); err != nil {
			return nil, err
		}
	}
	webFS, err := fs.Sub(web.DistFS, "dist")
	if err != nil {
		return nil, errors.New("failed to prepare embedded web assets")
	}

	ops, err := b.prepareOperations()
	if err != nil {
		return nil, err
	}
	if err := b.prepareTransports(ctx, apiTLS, webFS, ops, stdio, c.stdout); err != nil {
		return nil, err
	}
	if desktop != nil {
		desktop.stateMu.Lock()
		desktop.activity = func(ctx context.Context) (bool, error) {
			if b.execution.browserCapture != nil && b.execution.browserCapture.HasActiveWork() {
				return true, nil
			}
			active, err := b.storage.database.HasActiveWork(ctx)
			if err != nil || active {
				return active, err
			}
			return b.execution.localModels.HasActiveWork() || desktop.api.ActiveDesktopRequests() > 0, nil
		}
		desktop.stateMu.Unlock()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	runtime, err := app.New(*components, cfg.ShutdownTimeout)
	if err != nil {
		return nil, err
	}
	transferred = true
	return runtime, nil
}

// Adapt MITM's server return value to the lifecycle contract.
type proxyServer struct{ *mitm.Proxy }

func (p proxyServer) ListenAndServe() error {
	_, err := p.Proxy.ListenAndServe()
	return err
}

// Periodic and final grouping share the same bounded query/update contract.
func runFindingGroupingLoop(ctx context.Context, store engine.PendingGroupingStore, interval time.Duration, logger zerolog.Logger) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			batch, cancel := context.WithTimeout(ctx, 10*time.Second)
			_, err := engine.GroupPendingFindings(batch, store, "")
			cancel()
			if err != nil {
				logger.Warn().Err(err).Msg("periodic grouping batch failed")
			}
		}
	}
}
