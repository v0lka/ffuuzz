// Package api implements the Control API server for managing campaigns,
// recordings, findings, and real-time SSE streaming.
package api

import (
	"context"
	"crypto/tls"
	"errors"
	"io/fs"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/rs/zerolog"

	"ffuuzz/internal/config"
	"ffuuzz/internal/httputil"
	"ffuuzz/internal/metrics"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"ffuuzz/internal/privatetemp"
	"ffuuzz/internal/settings"
)

// RecordingStore defines the recording operations needed by the API.
type RecordingStore interface {
	operations.RecordingStore
	operations.RecordingCatalog
}

// Catalog reads use an explicit projection without command capabilities.
type campaignCatalogReader interface {
	List(context.Context, string, int, int) ([]model.Campaign, error)
}

// CampaignStore defines the campaign operations needed by the API.
type CampaignStore interface {
	operations.CampaignStore
	operations.CampaignFilterCreator
	operations.CampaignEditor
	List(ctx context.Context, statusFilter string, limit, offset int) ([]model.Campaign, error)
}

// FindingStore defines the finding operations needed by the API.
type FindingStore = operations.FindingStore

// HealthChecker provides database health checking.
type HealthChecker interface {
	Ping(ctx context.Context) error
}

// CaptureStatusReader is a read-only process-local projection of live recording.
type CaptureStatusReader interface{ CaptureStatus() model.CaptureStatus }

// Server wraps a Gin engine and all dependencies needed by API handlers.
type Server struct {
	build           *model.BuildInfo
	exports         *privatetemp.Pool
	streamSlots     chan struct{}
	streamCtx       context.Context
	cancelStreams   context.CancelFunc
	router          *gin.Engine
	httpServer      *http.Server
	pending         httputil.PendingConnections
	accessErr       error
	desktopRequests atomic.Int64
	recordingCounts summaryCounter
	campaignCatalog campaignCatalogReader
	campaignCounts  campaignSummaryCounter
	findingCounts   summaryCounter
	analysisCounts  analysisSummaryCounter
	findingTimeline findingTimelineReader
	baselines       BaselineReader
	health          HealthChecker
	webFS           fs.FS
	logger          zerolog.Logger
	settings        *settings.Service
	localModel      LocalModelService
	embeddingModel  LocalModelService
	metrics         prometheus.Gatherer

	analysisOps       analysisOps
	backendsOps       backendsOps
	campaignCommands  campaignCommands
	campaignQueries   campaignQueries
	crawlOps          crawlOps
	browserCaptureOps browserCaptureOps
	findingOps        findingOps
	gRPCOps           gRPCOps
	jobsOps           jobsOps
	learningOps       learningOps
	recordingOps      recordingOps
	reportOps         reportOps
	autopilot         AutopilotWorkspace
	capture           CaptureStatusReader
	dashboard         DashboardSummaryReader
}

// ServerConfig bundles all dependencies for the API server.
type ServerConfig struct {
	Build          *model.BuildInfo
	TLS            *tls.Config
	Exports        *privatetemp.Pool
	Addr           string
	Recordings     RecordingStore
	Campaigns      CampaignStore
	Findings       FindingStore
	Baselines      BaselineReader
	Health         HealthChecker
	WebFS          fs.FS // Embedded SPA assets (nil = SPA disabled)
	Logger         zerolog.Logger
	Settings       *settings.Service
	LocalModel     LocalModelService
	EmbeddingModel LocalModelService
	Operations     *operations.Service
	MCPHandler     http.Handler
	APIToken       string
	APIOrigins     []string
	Desktop        bool // Native host selects a pinned local origin and resource policy.
	Dashboard      DashboardSummaryReader
	Capture        CaptureStatusReader
	Metrics        prometheus.Gatherer
	Autopilot      AutopilotWorkspace
}

// NewServer creates a fully configured Gin-based API server.
func NewServer(cfg ServerConfig) (*Server, error) {
	// CLI owns the shared application service used by both REST and MCP.
	if cfg.Settings == nil {
		return nil, errors.New("API settings service is required")
	}
	if cfg.Operations == nil {
		return nil, errors.New("API operations service is required")
	}
	if cfg.Health == nil {
		return nil, errors.New("API health checker is required")
	}
	if cfg.Exports == nil {
		cfg.Exports = privatetemp.NewPool(4, 256<<20, 64<<20)
	}
	gin.SetMode(gin.ReleaseMode)
	router := gin.New()
	router.Use(gin.Recovery())

	s := &Server{
		build:           model.CopyBuildInfo(cfg.Build),
		router:          router,
		exports:         cfg.Exports,
		streamSlots:     make(chan struct{}, 64),
		campaignCatalog: cfg.Campaigns,

		baselines:      cfg.Baselines,
		health:         cfg.Health,
		webFS:          cfg.WebFS,
		logger:         cfg.Logger,
		settings:       cfg.Settings,
		localModel:     cfg.LocalModel,
		embeddingModel: cfg.EmbeddingModel,
		dashboard:      cfg.Dashboard,
		capture:        cfg.Capture,
		metrics:        cfg.Metrics,
		autopilot:      cfg.Autopilot,
	}
	// The composition root supplies storage-backed metrics for the active database.
	if s.metrics == nil {
		s.metrics = metrics.Registry()
	}
	s.recordingCounts, _ = cfg.Recordings.(summaryCounter)
	s.campaignCounts, _ = cfg.Campaigns.(campaignSummaryCounter)
	s.findingCounts, _ = cfg.Findings.(summaryCounter)
	s.analysisCounts, _ = cfg.Findings.(analysisSummaryCounter)
	s.findingTimeline, _ = cfg.Findings.(findingTimelineReader)
	s.streamCtx, s.cancelStreams = context.WithCancel(context.Background())
	// Resolve each handler family's narrow capability once at construction.
	s.analysisOps = cfg.Operations
	s.backendsOps = cfg.Operations
	s.campaignCommands = cfg.Operations
	s.campaignQueries = cfg.Operations
	s.crawlOps = cfg.Operations
	s.browserCaptureOps = cfg.Operations
	s.findingOps = cfg.Operations
	s.gRPCOps = cfg.Operations
	s.jobsOps = cfg.Operations
	s.learningOps = cfg.Operations
	s.recordingOps = cfg.Operations
	s.reportOps = cfg.Operations

	// Middleware: X-Request-ID injection + request logging
	router.Use(s.requestIDMiddleware())
	router.Use(s.loggingMiddleware())

	// Health & metrics
	router.GET("/healthz", s.healthz)
	router.GET("/metrics", s.metricsHandler())
	if cfg.MCPHandler != nil {
		router.Any("/mcp", gin.WrapH(cfg.MCPHandler))
	}

	// Control routes and wire metadata share one declaration catalog.
	s.registerControlRoutes(router.Group("/api/v1"))

	// Root redirect → SPA
	router.GET("/", func(c *gin.Context) {
		c.Redirect(http.StatusFound, "/ui/")
	})

	// Embedded SPA
	router.GET("/ui/*filepath", s.spaHandler)

	accessHandler, accessErr := controlAccess(router, cfg)
	s.accessErr = accessErr
	if cfg.Desktop {
		accessHandler = s.desktopHandler(accessHandler)
	}
	// Never mutate a caller-owned TLS configuration.
	var listenerTLS *tls.Config
	if cfg.TLS != nil {
		listenerTLS = cfg.TLS.Clone()
		listenerTLS.MinVersion = max(listenerTLS.MinVersion, tls.VersionTLS12)
	}
	s.httpServer = &http.Server{TLSConfig: listenerTLS,
		Addr:              cfg.Addr,
		ConnState:         s.pending.Track,
		Handler:           limitResponseWrites(limitReadExecution(limitRequestBodies(accessHandler, requestBodyTimeout), 30*time.Second), 31*time.Second),
		ReadHeaderTimeout: 10 * time.Second,
		// Expire unused keep-alive connections without limiting active progress streams.
		IdleTimeout: 60 * time.Second,
	}

	return s, nil
}

// ListenAndServe starts the API server.
func (s *Server) ListenAndServe() error {
	if s.accessErr != nil {
		return s.accessErr
	}
	if s.httpServer.TLSConfig != nil {
		return s.httpServer.ListenAndServeTLS("", "")
	}
	host, _, _ := net.SplitHostPort(s.httpServer.Addr)
	if !config.LocalAPIHost(host) {
		return errors.New("network API requires TLS")
	}
	return s.httpServer.ListenAndServe()
}

// Shutdown gracefully shuts down the API server.
func (s *Server) Shutdown(ctx context.Context) error {
	s.cancelStreams()
	s.pending.StopAdmission()
	return s.httpServer.Shutdown(ctx)
}

func (s *Server) requestIDMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		reqID := c.GetHeader("X-Request-ID")
		if reqID == "" || !ValidateRequestID(reqID) {
			reqID = httputil.NewRequestID()
		}
		c.Set("request_id", reqID)
		c.Header("X-Request-ID", reqID)
		c.Next()
	}
}

func (s *Server) loggingMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Next()

		reqID, _ := c.Get("request_id")
		rid, _ := reqID.(string)
		s.logger.Info().
			Str("request_id", rid).
			Int("status", c.Writer.Status()).
			Str("method", c.Request.Method).
			Str("path", c.Request.URL.Path).
			Msg("api request")
	}
}

func (s *Server) healthz(c *gin.Context) {
	status := "ok"
	dbStatus := "ok"

	if err := s.health.Ping(c.Request.Context()); err != nil {
		status = "degraded"
		dbStatus = classifyDBError(err)
		s.logger.Error().Err(err).Msg("health check: database ping failed")
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"status":  status,
			"db":      dbStatus,
			"version": s.buildVersion(),
			"build":   s.build,
			"time":    time.Now().UTC().Format(time.RFC3339),
		})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"status":  status,
		"db":      dbStatus,
		"version": s.buildVersion(),
		"build":   s.build,
		"time":    time.Now().UTC().Format(time.RFC3339),
	})
}

// classifyDBError returns a sanitized error category without exposing internal details.
func classifyDBError(err error) string {
	if errors.Is(err, context.DeadlineExceeded) {
		return "timeout"
	}
	if errors.Is(err, context.Canceled) {
		return "canceled"
	}
	msg := err.Error()
	if strings.Contains(msg, "connection refused") {
		return "connection_refused"
	}
	if strings.Contains(msg, "connection reset") {
		return "connection_reset"
	}
	return "unavailable"
}

func (s *Server) metricsHandler() gin.HandlerFunc {
	h := promhttp.HandlerFor(s.metrics, promhttp.HandlerOpts{})
	return func(c *gin.Context) {
		h.ServeHTTP(c.Writer, c.Request)
	}
}

func errorResponse(c *gin.Context, status int, code, message string) {
	reqID, _ := c.Get("request_id")
	rid, _ := reqID.(string)
	c.JSON(status, errorView{Error: code, Message: message, RequestID: rid})
}

// internalError logs the real error and returns a generic message to the client.
func (s *Server) internalError(c *gin.Context, code string, err error) {
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		s.operationError(c, err)
		return
	}
	if public := operations.PublicError(err); public.Code == "STORAGE_LIMIT" {
		s.operationError(c, err)
		return
	}
	reqID, _ := c.Get("request_id")
	rid, _ := reqID.(string)
	s.logger.Error().Err(err).Str("request_id", rid).Str("error_code", code).Msg("internal error")
	c.JSON(http.StatusInternalServerError, errorView{Error: code, Message: "internal server error", RequestID: rid})
}

// parsePagination extracts limit and offset query parameters with defaults (50, 0).
// If parsing fails, defaults are used and a warning is logged.
// Upper bounds retain legacy clamping; negative values fail shared validation.
func (s *Server) parsePagination(c *gin.Context) (limit, offset int, ok bool) {
	limit, err := strconv.Atoi(c.DefaultQuery("limit", strconv.Itoa(operations.DefaultPageSize)))
	if err != nil {
		s.logger.Warn().Err(err).Str("param", "limit").Msg("invalid pagination parameter, using default")
		limit = operations.DefaultPageSize
	}
	if limit == 0 {
		limit = operations.DefaultPageSize
	}
	if limit > operations.MaxPageSize {
		s.logger.Warn().Int("limit", limit).Msg("pagination limit exceeds maximum, capping at 50")
		limit = operations.MaxPageSize
	}
	offset, err = strconv.Atoi(c.DefaultQuery("offset", "0"))
	if err != nil {
		s.logger.Warn().Err(err).Str("param", "offset").Msg("invalid pagination parameter, using default")
		offset = 0
	}
	const maxOffset = operations.MaxPageOffset
	if offset > maxOffset {
		s.logger.Warn().Int("offset", offset).Msg("pagination offset exceeds maximum, capping at 1000000")
		offset = maxOffset
	}
	if err := operations.ValidatePage(limit, offset); err != nil {
		s.operationError(c, err)
		return 0, 0, false
	}
	return limit, offset, true
}

func (s *Server) buildVersion() string {
	if s.build != nil {
		return s.build.Release
	}
	return "dev"
}
