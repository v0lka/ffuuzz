// Package operations composes transport-independent application services.
package operations

import (
	"context"
	"errors"
)

// Service preserves the public API while delegating to focused services.
type Service struct {
	browserCapture ManualBrowser
	*coordinator
	*backendRegistry
	*RecordingService
	*CampaignService
	*FindingService
	*AnalysisService
	*ReportService
	*GRPCService
	*CrawlService
	*LearningService
	*ProgressService
}

// New requires an explicit durable ledger; missing persistence fails construction.
func New(cfg Config) (*Service, error) {
	if _, ok := cfg.Ledger.(DurableLedger); !ok {
		return nil, errors.New("durable operation ledger is required")
	}
	if (cfg.RunControls == nil) != (cfg.CancelRun == nil) {
		return nil, errors.New("run controls and cancellation delivery must be configured together")
	}
	return newService(cfg), nil
}

// NewEphemeral deliberately opts into process-local receipts for tests or transient tools.
func NewEphemeral(cfg Config) *Service {
	if cfg.Ledger == nil {
		cfg.Ledger = NewMemoryLedger()
	}
	return newService(cfg)
}

// One coordinator and provider registry serve every application capability.
func newService(cfg Config) *Service {

	// Wire shared job receipts, admission, cancellation and shutdown.
	coordinator := newCoordinator(cfg)

	// Wire recording import, queries, endpoint trees and cURL export.
	recordings := &RecordingService{coordinator: coordinator,
		cfg: recordingDependencies{
			Recordings: cfg.Recordings,
		},
	}

	// Wire finding queries, reproduction and confined evidence reads.
	findings := &FindingService{
		cfg: findingDependencies{
			Runs:                 cfg.Runs,
			ArtifactDir:          cfg.ArtifactDir,
			Artifacts:            cfg.Artifacts,
			Findings:             cfg.Findings,
			PreparedReproduction: cfg.PreparedReproduction,
			MLPaused:             cfg.MLPaused,
		},
		coordinator: coordinator,
	}

	// Wire native gRPC schema, replay and campaign operations.
	grpc := &GRPCService{
		cfg: grpcDependencies{
			GRPCExplorer: cfg.GRPCExplorer,
			GRPCFlow:     cfg.GRPCFlow,
			GRPCReplayer: cfg.GRPCReplayer,
			GRPCSchemas:  cfg.GRPCSchemas,
		},
		coordinator: coordinator,
	}

	// Wire crawl validation and lifecycle commands.
	crawls := &CrawlService{coordinator: coordinator,
		cfg: crawlDependencies{
			Crawler: cfg.Crawler,
		},
	}

	// Wire server-owned LLM backend selection and capability checks.
	backends := &backendRegistry{
		cfg: backendDependencies{
			Analyzer:        cfg.Analyzer,
			LLMBackends:     cfg.LLMBackends,
			ReportGenerator: cfg.ReportGenerator,
			ResolveLLM:      cfg.ResolveLLM,
		},
	}

	// Wire campaign preparation, configuration, commands and statistics.
	campaigns := &CampaignService{
		cfg: campaignDependencies{
			Runs:              cfg.Runs,
			RunRepeater:       cfg.RunRepeater,
			RunInputs:         cfg.RunInputs,
			Campaigns:         cfg.Campaigns,
			StopCampaigns:     cfg.StopCampaigns,
			Findings:          cfg.Findings,
			MLPaused:          cfg.MLPaused,
			OnStatisticsError: cfg.OnStatisticsError,
			Recordings:        cfg.Recordings,
			Runner:            cfg.Runner,
		},
		coordinator: coordinator,
		backends:    backends,
	}

	// Wire bounded finding exports and consistent campaign reports.
	reports := &ReportService{
		cfg: reportDependencies{
			ArtifactDir: cfg.ArtifactDir,
			Artifacts:   cfg.Artifacts,
			GRPCReports: cfg.GRPCReports,
			Reports:     cfg.Reports,
		},
		coordinator: coordinator,
		findings:    findings,
	}

	// Wire LLM analysis, batch jobs, history and generated reports.
	analysis := &AnalysisService{
		cfg: analysisDependencies{
			AnalysisHistory:   cfg.AnalysisHistory,
			BatchJobs:         cfg.BatchJobs,
			Campaigns:         cfg.Campaigns,
			Findings:          cfg.Findings,
			LLMReports:        cfg.LLMReports,
			OnBackgroundError: cfg.OnBackgroundError,
			Reports:           cfg.Reports,
		},
		coordinator: coordinator,
		backends:    backends,
		campaigns:   campaigns,
		findings:    findings,
	}

	// Wire review history and optional ML operations, including paused history.
	learning := &LearningService{
		cfg: learningDependencies{
			ArtifactDir:              cfg.ArtifactDir,
			Artifacts:                cfg.Artifacts,
			Campaigns:                cfg.Campaigns,
			Embeddings:               cfg.Embeddings,
			EmbeddingsEnabled:        cfg.EmbeddingsEnabled,
			EmbeddingsTimeoutSeconds: cfg.EmbeddingsTimeoutSeconds,
			Findings:                 cfg.Findings,
			Learning:                 cfg.Learning,
			MLPaused:                 cfg.MLPaused,
			MLOfflinePaused:          cfg.MLPaused || cfg.MLOfflinePaused,
			MLTriage:                 cfg.MLTriage,
			ResponseClusters:         cfg.ResponseClusters,
		},
		coordinator: coordinator,
		campaigns:   campaigns,
		findings:    findings,
	}

	// Wire bounded progress observation across operation kinds.
	progress := &ProgressService{
		cfg: progressDependencies{
			GRPCFlow: cfg.GRPCFlow,
		},
		coordinator: coordinator,
		campaigns:   campaigns,
		crawls:      crawls,
		findings:    findings,
	}

	return &Service{
		browserCapture:   cfg.BrowserCapture,
		RecordingService: recordings,
		CampaignService:  campaigns,
		FindingService:   findings,
		AnalysisService:  analysis,
		ReportService:    reports,
		GRPCService:      grpc,
		CrawlService:     crawls,
		LearningService:  learning,
		ProgressService:  progress,
		backendRegistry:  backends,
		coordinator:      coordinator,
	}
}

// The facade combines generic runtime drain with subject-owned LLM acceptance checks.
func (s *Service) Close(ctx context.Context) error {
	err := s.coordinator.Close(ctx)
	analysis := s.AnalysisService
	analysis.admissionsMu.Lock()
	pending := len(analysis.admissions) > 0
	analysis.admissionsMu.Unlock()
	if pending {
		return errors.Join(err, errors.New("operation receipt reconciliation is incomplete"))
	}
	return err
}
