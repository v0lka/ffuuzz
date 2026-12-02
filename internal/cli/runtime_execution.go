package cli

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/browsercapture"
	"ffuuzz/internal/buildinfo"
	"ffuuzz/internal/config"
	"ffuuzz/internal/corpus"
	"ffuuzz/internal/crawler"
	"ffuuzz/internal/db"
	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/engine"
	"ffuuzz/internal/grpcflow"
	"ffuuzz/internal/grpcproxy"
	"ffuuzz/internal/grpcreplay"
	"ffuuzz/internal/llm"
	"ffuuzz/internal/localmodel"
	"ffuuzz/internal/logging"
	"ffuuzz/internal/mitm"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/recorder"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/store"
	"ffuuzz/internal/traffic"
)

type runtimeExecution struct {
	autopilotTasks     *autopilot.TaskService
	autopilotWorkspace *autopilot.Workspace
	backends           *llm.Registry
	localModel         *localmodel.Manager
	embeddingModel     *localmodel.Manager
	localModels        localmodel.Managers
	embeddings         *llm.ManagedEmbeddings
	build              *model.BuildInfo
	engine             *engine.Engine
	network            *traffic.Controller
	recorder           *recorder.DBRecorder
	grpcSchemas        *db.GRPCSchemaStore
	grpcHistory        *db.GRPCHistoryStore
	grpcClient         *grpcreplay.Client
	grpc               *grpcflow.Service
	crawler            *crawler.Service
	browserCapture     *browsercapture.Service
}

// Construct HTTP execution with the shared network and artifact budgets.
func (b *runtimeBuilder) prepareEngine(ctx context.Context) error {
	cfg, logger := b.cfg, b.logger
	components := &b.components
	database, recordingStore, campaignStore := b.storage.database, b.storage.recordings, b.storage.campaigns
	findingStore, artifactStore, baselineRepository := b.storage.findings, b.storage.artifacts, b.storage.baselines
	// Freeze server-owned connections before accepting campaign or analysis work.
	if cfg.LLM.Mode == "managed" {
		resolved, err := cfg.LLM.Resolve()
		if err != nil {
			return err
		}
		cfg.LLM = resolved
		if cfg.SettingOrigins == nil {
			cfg.SettingOrigins = map[string]config.SettingOrigin{}
		}
		for _, field := range []string{"llm.model", "llm.max_tokens", "llm.context_tokens", "llm.context_preflight", "llm.timeout"} {
			cfg.SettingOrigins[field] = config.SettingOrigin{Source: config.SettingRuntime}
		}
	}
	cache := cfg.LocalModelDir
	if cache == "" {
		base, err := os.UserCacheDir()
		if err != nil {
			return errors.New("local model cache location unavailable")
		}
		cache = filepath.Join(base, "ffuuzz", "local-model")
	}
	manager := localmodel.New(cache)
	embeddingModel := localmodel.NewEmbedding(cache)
	b.execution.localModel = manager
	b.execution.embeddingModel = embeddingModel
	models := localmodel.Managers{manager, embeddingModel}
	b.execution.localModels = models
	b.components.LocalModel = models
	embedding := localmodel.EmbeddingModel()
	embeddings := llm.NewManagedEmbeddings(embeddingModel, model.EmbeddingIdentity{
		Model: embedding.ID, Digest: embedding.SHA256, Dimension: localmodel.EmbeddingDimension,
	}, embeddingModel.CheckPrepared)
	b.execution.embeddings = embeddings
	llmRegistry, err := llm.NewRegistry(cfg.LLM, cfg.LLMBackends, logger, manager)
	if err != nil {
		logger.Error().Err(logging.ErrorForLog(err)).Msg("failed to create LLM connections")
		return errors.New("application initialization failed")
	}
	llmProvider, _ := llmRegistry.Get("")
	if llmProvider != nil {
		logger.Info().Str("provider", cfg.LLM.Provider).Str("model", cfg.LLM.Model).Msg("llm triage enabled")
	} else {
		logger.Info().Msg("llm triage disabled")
	}

	artifactBudget, err := prepareArtifactStorage(ctx, cfg, database, logger)
	if err != nil {
		return err
	}

	corpusMgr := corpus.NewManager(recordingStore, logger)

	corpusMgr.SetLimits(cfg.Storage)
	// Every outbound protocol shares one application-owned admission controller.
	network := traffic.New(cfg.Runtime.MaxWorkers, cfg.Runtime.RPS)
	components.Traffic = network
	build := buildinfo.Current()
	eng := engine.NewEngine(
		campaignStore,
		findingStore,
		artifactStore,
		corpusMgr,
		cfg.ArtifactDir,
		logger,
		engine.WithBuildInfo(build),
		engine.WithBaselineRepository(baselineRepository),
		engine.WithRunInputs(campaignStore, cfg.Storage),
		engine.WithMLPaused(cfg.PauseMLDetectors),
		engine.WithEmbeddings(embeddings),
		engine.WithRuntimeLimits(cfg.Runtime),
		engine.WithTrafficController(network),
		// Candidates, controls and reproduction share the explicit upstream TLS policy.
		engine.WithReplayClient(&http.Client{Transport: replayer.NewTransport(cfg.TLSSkipVerify), Timeout: cfg.ReqTimeout}),
		engine.WithArtifactPipeline(cfg.ArtifactPipeline),
		engine.WithArtifactWriter(artifactBudget.Write),
		engine.WithVerifiedArtifactReader(func(ctx context.Context, path string, size int64, digest string) ([]byte, error) {
			return artifactio.ReadVerified(ctx, cfg.ArtifactDir, path, size, digest)
		}),
		engine.WithArtifactBatchWriter(artifactBudget.WriteBatch),
		// SQL batching acknowledges commit before workers publish evidence files.
		engine.WithFindingBatching(cfg.BatchFindings),
		// Model preparation shares campaign selection but has no replay-time calls.
		engine.WithLLMBackendResolver(func(id string) (mutate.PayloadGenerator, error) {
			p, err := llmRegistry.Get(id)
			if err != nil {
				return nil, err
			}
			generator, ok := p.(mutate.PayloadGenerator)
			if !ok {
				return nil, llm.ErrBackendUnavailable
			}
			return generator, nil
		}),
	)

	components.Engine = eng
	recoverCampaigns, stopRecovery := context.WithTimeout(ctx, 30*time.Second)
	_, recoveryErr := eng.RecoverStuckCampaigns(recoverCampaigns)
	stopRecovery()
	if recoveryErr != nil {
		logger.Error().Err(logging.ErrorForLog(recoveryErr)).Msg("campaign recovery failed")
		return errors.New("application initialization failed")
	}
	b.execution.backends, b.execution.build = llmRegistry, build
	b.execution.engine, b.execution.network = eng, network
	return nil
}

// Capture protocols share ownership, traffic admission and loss accounting.
func (b *runtimeBuilder) prepareCapture(ctx context.Context) error {
	cfg, logger := b.cfg, b.logger
	components := &b.components
	database, recordingStore := b.storage.database, b.storage.recordings
	network, build := b.execution.network, b.execution.build
	resolver := endpoint.NewResolver(recordingStore, logger)
	components.Resolver = resolver
	if err := resolver.RebuildFromDB(ctx); err != nil {
		logger.Error().Err(err).Msg("endpoint resolver rebuild failed (continuing without pre-existing collapses)")
	}

	rec := recorder.NewDBRecorder(recordingStore, resolver, logger)

	cs, err := store.NewCertStore(cfg.CertCache, cfg.TLS, logger)
	if err != nil {
		return errors.New("failed to create cert store")
	}

	// Native RPC history and workers share stores and traffic admission across transports.
	grpcSchemas := db.NewGRPCSchemaStore(database.DB)
	grpcHistory := db.NewGRPCHistoryStore(database.DB)
	if err := grpcHistory.Recover(ctx); err != nil {
		logger.Error().Err(logging.ErrorForLog(err)).Msg("gRPC campaign recovery failed")
		return errors.New("application initialization failed")
	}
	grpcClient := grpcreplay.New(network.Acquire)
	grpcFlow := grpcflow.New(grpcHistory, grpcSchemas, grpcClient)
	grpcFlow.Build = model.CopyBuildInfo(build)
	grpcFlow.OnError = func(err error) {
		logger.Error().Err(err).Msg("gRPC campaign persistence failed; inspect history before retrying")
	}
	// Both proxy protocols report capture loss through the same private status view.
	grpcCapture := rec.GRPCRecorder(grpcFlow, grpcSchemas)
	components.Capture = grpcCapture
	components.GRPC = grpcFlow
	proxy := mitm.New(mitm.Config{
		ListenAddr:     cfg.ProxyAddress,
		AuthToken:      cfg.ProxyToken,
		AcquireForward: network.Acquire,
		ForwardTimeout: cfg.ReqTimeout,
		CertStore:      cs,
		Recorder:       rec,
		MaxBodyBytes:   cfg.MaxBodyBytes,
		TLSSkipVerify:  cfg.TLSSkipVerify,
		Logger:         logger,
		GRPCHandler: func(target string) http.Handler {
			return grpcproxy.Handler(target, grpcClient.ProxyForwarder(grpcreplay.ProxyPolicy{Timeout: cfg.ReqTimeout, TLSSkipVerify: cfg.TLSSkipVerify}), grpcCapture)
		},
	})

	components.Proxy = proxyServer{proxy}
	// Manual capture owns its listener and atomic provenance independently of endpoint baskets.
	browserStore := database.NewBrowserCaptureStore()
	browserService := browsercapture.New(browserStore, browsercapture.NewChromeLauncher(), browserCaptureProxyFactory(cs, logger, network.Acquire, protectedBrowserPorts(cfg.APIAddress, cfg.ProxyAddress), browserStore.ReserveProxyPort), browsercapture.Options{Duration: manualBrowserDuration, ForbiddenPorts: protectedBrowserPorts(cfg.APIAddress, cfg.ProxyAddress)})
	b.execution.browserCapture = browserService
	components.BrowserCapture = browserService
	if err := browserStore.Recover(ctx); err != nil {
		return errors.New("manual browser capture recovery failed")
	}
	crawlSvc := crawler.New(db.NewCrawlStore(database.DB), recordingStore, crawlProxyFactory(cs, cfg.TLSSkipVerify, logger, network.Acquire), os.Getenv("FFUUZZ_CHROME_PATH"), logger)
	components.Crawler = crawlSvc
	if err := crawlSvc.Recover(ctx); err != nil {
		return errors.New("crawl recovery failed")
	}

	b.execution.recorder = rec
	b.execution.grpcSchemas, b.execution.grpcHistory = grpcSchemas, grpcHistory
	b.execution.grpcClient, b.execution.grpc, b.execution.crawler = grpcClient, grpcFlow, crawlSvc
	return nil
}
