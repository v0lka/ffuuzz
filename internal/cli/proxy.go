package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"ffuuzz/internal/config"
	"ffuuzz/internal/logging"
	"ffuuzz/internal/mitm"
	"ffuuzz/internal/model"
	"ffuuzz/internal/recorder"
	"ffuuzz/internal/store"
	"ffuuzz/internal/traffic"
)

func (c *CLI) runProxy(args []string) int {
	fs := flag.NewFlagSet("proxy", flag.ContinueOnError)
	fs.SetOutput(c.stderr)
	// Share secure TLS defaults and environment parsing with the serve command.
	tlsSettings := make(map[string]string)
	if value := os.Getenv("FFUUZZ_TLS_SKIP_VERIFY"); value != "" {
		tlsSettings["FFUUZZ_TLS_SKIP_VERIFY"] = value
	}
	tlsDefaults, tlsErrors := config.ParseSettings(tlsSettings)
	skipVerify := fs.Bool("tls-skip-verify", tlsDefaults.TLSSkipVerify, "Skip upstream certificate verification for a controlled test environment")

	bind := fs.String("bind", "127.0.0.1", "proxy listen host; nonlocal access requires FFUUZZ_PROXY_TOKEN")
	port := fs.Int("port", 8080, "port to listen on")
	out := fs.String("out", "log.jsonl", "jsonl output file")
	cadir := fs.String("cert-dir", "certs", "certs directory (for root CA and leaf certs)")
	maxBodyKB := fs.Int("maxbodykb", 64, "max body KB to record")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		_, _ = fmt.Fprintln(c.stderr, "proxy does not accept positional arguments")
		return 2
	}
	logger := logging.New(c.stderr)
	for _, fieldErr := range tlsErrors {
		logger.Warn().Str("field", fieldErr.Field).Msg("invalid TLS setting; retaining secure default")
	}
	if *maxBodyKB < 1 || *maxBodyKB > 65536 {
		logger.Error().Msg("maxbodykb must be between 1 and 65536")
		return 2
	}

	address := net.JoinHostPort(*bind, strconv.Itoa(*port))
	token := os.Getenv("FFUUZZ_PROXY_TOKEN")
	if err := config.ValidateProxyAccess(address, token); err != nil {
		logger.Error().Err(err).Msg("unsafe proxy configuration")
		return 1
	}
	rec, err := recorder.NewJSONL(*out)
	if err != nil {
		logger.Error().Err(err).Msg("failed to initialize recorder")
		return 1
	}
	defer func() {
		if err := rec.Close(); err != nil {
			logger.Warn().Err(err).Msg("error closing recorder")
		}
	}()

	certCfg := config.CertCacheConfig{
		MaxEntries: 1000,
		CertDir:    *cadir,
	}
	tlsCfg := config.TLSConfig{}

	cs, err := store.NewCertStore(certCfg, tlsCfg, logger)
	if err != nil {
		logger.Error().Err(err).Msg("failed to create certstore")
		return 1
	}

	limits := model.DefaultRuntimeLimits()
	network := traffic.New(limits.MaxWorkers, limits.RPS)
	defer func() { _ = network.Close(context.Background()) }()
	cfg := mitm.Config{
		ForwardTimeout: 10 * time.Second,
		AcquireForward: network.Acquire,
		ListenAddr:     address,
		AuthToken:      token,
		CertStore:      cs,
		Recorder:       rec,
		MaxBodyBytes:   (*maxBodyKB) * 1024,
		TLSSkipVerify:  *skipVerify,
		Logger:         logger,
	}

	logger.Info().Str("addr", cfg.ListenAddr).Str("out", *out).Msg("starting ffuuzz proxy")
	proxy := mitm.New(cfg)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)

	go func() {
		if _, err := proxy.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error().Err(err).Msg("proxy exited")
			errCh <- err
		}
	}()

	serverFailed := false
	select {
	case <-ctx.Done():
		logger.Info().Msg("shutting down proxy")
	case srvErr := <-errCh:
		serverFailed = true
		logger.Error().Err(srvErr).Msg("proxy error, initiating shutdown")
		stop()
	}
	shutCtx, shutCancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer shutCancel()
	if err := proxy.Shutdown(shutCtx); err != nil {
		logger.Warn().Err(err).Msg("proxy shutdown error")
		return 1
	}

	if serverFailed {
		return 1
	}
	return 0
}
