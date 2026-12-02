package cli

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"time"

	"ffuuzz/internal/api"
	"ffuuzz/internal/config"
	"ffuuzz/internal/localdb"
	"ffuuzz/internal/logging"
)

// The native host owns private pipes; HTTP clients receive no process controls.
type desktopEvent struct {
	Schema          int    `json:"schema"`
	Type            string `json:"type"`
	ID              string `json:"id,omitempty"`
	Stage           string `json:"stage,omitempty"`
	URL             string `json:"url,omitempty"`
	Token           string `json:"token,omitempty"`
	ManagedDatabase bool   `json:"managed_database,omitempty"`
	Known           bool   `json:"known"`
	Active          bool   `json:"active"`
	OK              bool   `json:"ok"`
	Code            string `json:"code,omitempty"`
}

type desktopRuntime struct {
	database     *localdb.Manager
	listener     net.Listener
	api          *api.Server
	settingsPath string
	output       io.Writer
	cancel       context.CancelFunc
	outputMu     sync.Mutex
	stateMu      sync.RWMutex
	activity     func(context.Context) (bool, error)
	cleanupErr   error
	startupCode  string
}

func (d *desktopRuntime) send(event desktopEvent) {
	d.outputMu.Lock()
	defer d.outputMu.Unlock()
	event.Schema = 1
	if err := json.NewEncoder(d.output).Encode(event); err != nil {
		d.cancel()
	}
}

// A retained listener is closed even if construction fails before Serve begins.
type boundDesktopAPI struct {
	*api.Server
	listener net.Listener
}

func (s boundDesktopAPI) ListenAndServe() error { return s.Serve(s.listener) }
func (s boundDesktopAPI) Shutdown(ctx context.Context) error {
	err := s.Server.Shutdown(ctx)
	closeErr := s.listener.Close()
	if errors.Is(closeErr, net.ErrClosed) {
		closeErr = nil
	}
	return errors.Join(err, closeErr)
}

// Desktop explicitly selects a managed profile; serve continues using its external DSN.
func (c *CLI) runDesktop(args []string) int {
	// Broken host output must cancel cleanup rather than terminate Go with SIGPIPE.
	parent, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM, syscall.SIGPIPE)
	defer stop()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	events := &desktopRuntime{output: protocolWriter{c.stdout}, cancel: cancel}
	flags := flag.NewFlagSet("desktop", flag.ContinueOnError)
	flags.SetOutput(c.stderr)
	bundle := flags.String("bundle-dir", "", "Application Contents directory")
	profile := flags.String("profile-dir", "", "Private persistent profile directory")
	err := flags.Parse(args)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil || flags.NArg() != 0 || !filepath.IsAbs(*bundle) || !filepath.IsAbs(*profile) {
		events.send(desktopEvent{Type: "error", Code: "INVALID_DESKTOP_PROFILE"})
		return 1
	}
	if runtime.GOOS != "darwin" || runtime.GOARCH != "arm64" {
		events.send(desktopEvent{Type: "error", Code: "DESKTOP_UNSUPPORTED"})
		return 1
	}
	manager, err := localdb.New(localdb.Config{BundleDir: *bundle, ProfileDir: *profile})
	if err != nil {
		events.send(desktopEvent{Type: "error", Code: localdb.Code(err)})
		return 1
	}
	cfg, err := loadDesktopConfig(*profile)
	if err != nil {
		events.send(desktopEvent{Type: "error", Code: "INVALID_DESKTOP_SETTINGS"})
		return 1
	}
	// Bind once, then give access validation and WebKit the same concrete origin.
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		events.send(desktopEvent{Type: "error", Code: "DESKTOP_LISTENER_FAILED"})
		return 1
	}
	defer func() { _ = listener.Close() }()
	cfg.APIAddress = listener.Addr().String()
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		events.send(desktopEvent{Type: "error", Code: "DESKTOP_TOKEN_FAILED"})
		return 1
	}
	cfg.APIToken = hex.EncodeToString(secret)
	events.database, events.listener, events.cancel = manager, listener, cancel
	events.settingsPath = filepath.Join(*profile, ".env")
	go events.readCommands(ctx, os.Stdin)
	events.send(desktopEvent{Type: "stage", Stage: "database"})
	logger := logging.New(c.stderr)
	application, err := c.assembleRuntime(ctx, cfg, logger, false, events)
	if err != nil {
		if ctx.Err() != nil && events.cleanupErr == nil {
			events.send(desktopEvent{Type: "stopped", OK: true})
			return 0
		}
		logger.Error().Err(err).Msg("desktop initialization failed")
		code := events.startupCode
		if code == "" {
			code = "DESKTOP_STARTUP_FAILED"
		}
		events.send(desktopEvent{Type: "error", Code: code})
		events.send(desktopEvent{Type: "stopped", OK: false})
		return 1
	}
	// The host's lifetime cancels work, while Runtime retains PostgreSQL until SQL closes.
	done := make(chan error, 1)
	go func() { done <- application.Run(ctx) }()
	origin := "http://" + cfg.APIAddress
	if err = waitDesktopReady(ctx, origin, cfg.APIToken, done); err != nil {
		quitRequested := ctx.Err() != nil
		cancel()
		// Readiness consumes done only when Run has already returned.
		var exited *desktopExitError
		var runErr error
		if errors.As(err, &exited) {
			runErr = exited.cause
		} else {
			runErr = <-done
		}
		if quitRequested {
			err = runErr
		} else {
			err = errors.Join(err, runErr)
		}
		if err != nil {
			events.send(desktopEvent{Type: "error", Code: "DESKTOP_NOT_READY"})
		}
	} else {
		events.send(desktopEvent{Type: "ready", URL: origin + "/ui/", Token: cfg.APIToken, ManagedDatabase: true})
		select {
		case err = <-done:
		case <-ctx.Done():
			events.send(desktopEvent{Type: "stage", Stage: "stopping"})
			err = <-done
		}
	}
	events.send(desktopEvent{Type: "stopped", OK: err == nil})
	if err != nil {
		logger.Error().Err(err).Msg("desktop shutdown incomplete")
		return 1
	}
	return 0
}

// Desktop paths and access policy cannot be redirected by saved external-server settings.
func loadDesktopConfig(profile string) (*config.Config, error) {
	cfg, err := config.LoadFile(nil, filepath.Join(profile, ".env"))
	if err != nil {
		return nil, err
	}
	cfg.APIAddress = "127.0.0.1:0"
	cfg.APIOrigins = nil
	cfg.APITLSCert, cfg.APITLSKey = "", ""
	cfg.MCPToken = ""
	cfg.MCPOrigins = nil
	cfg.ArtifactDir = filepath.Join(profile, "artifacts")
	cfg.CertCache.CertDir = filepath.Join(profile, "certs")
	cfg.CertCache.MemoryOnly = false
	cfg.DatabaseURI = "postgres://ffuuzz@localhost/ffuuzz?sslmode=disable"
	cfg.ReadScaling.ReplicaURI = ""
	for _, field := range []string{"api_address", "database_uri", "artifact_dir", "cert_cache.cert_dir", "cert_cache.memory_only"} {
		cfg.SettingOrigins[field] = config.SettingOrigin{Source: config.SettingRuntime}
	}
	return cfg, nil
}

// Private commands are bounded and contain no executable paths or database credentials.
func (d *desktopRuntime) readCommands(ctx context.Context, input io.Reader) {
	defer d.cancel()
	scanner := bufio.NewScanner(input)
	scanner.Buffer(make([]byte, 1024), 4096)
	for scanner.Scan() {
		var command struct {
			Schema int    `json:"schema"`
			Type   string `json:"type"`
			ID     string `json:"id"`
		}
		decoder := json.NewDecoder(bytes.NewReader(scanner.Bytes()))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&command) != nil || decoder.Decode(new(any)) != io.EOF || command.Schema != 1 || len(command.ID) > 128 {
			d.send(desktopEvent{Type: "error", Code: "INVALID_HOST_COMMAND"})
			return
		}
		switch command.Type {
		case "shutdown":
			return
		case "activity":
			d.stateMu.RLock()
			activity := d.activity
			d.stateMu.RUnlock()
			active, known := true, false
			if activity != nil {
				probe, cancel := context.WithTimeout(ctx, 2*time.Second)
				var err error
				active, err = activity(probe)
				known = err == nil
				cancel()
			}
			d.send(desktopEvent{Type: "activity", ID: command.ID, Known: known, Active: active})
		default:
			d.send(desktopEvent{Type: "error", Code: "INVALID_HOST_COMMAND"})
			return
		}
		if ctx.Err() != nil {
			return
		}
	}
}

type desktopExitError struct{ cause error }

func (e *desktopExitError) Error() string { return "desktop runtime exited before readiness" }
func (e *desktopExitError) Unwrap() error { return e.cause }

func waitDesktopReady(ctx context.Context, origin, token string, done <-chan error) error {
	timeout := time.NewTimer(30 * time.Second)
	defer timeout.Stop()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer client.CloseIdleConnections()
	for {
		select {
		case err := <-done:
			return &desktopExitError{cause: err}
		case <-ctx.Done():
			return ctx.Err()
		case <-timeout.C:
			return errors.New("desktop readiness timed out")
		case <-ticker.C:
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+"/healthz", nil)
			if err != nil {
				return err
			}
			request.Header.Set("Authorization", "Bearer "+token)
			response, err := client.Do(request)
			if err == nil {
				_ = response.Body.Close()
				if response.StatusCode == http.StatusOK {
					return nil
				}
			}
		}
	}
}
