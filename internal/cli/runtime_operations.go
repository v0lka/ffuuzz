package cli

import (
	"ffuuzz/internal/db"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"ffuuzz/internal/triage"
)

// Both transports receive one application facade and the same execution services.
func (b *runtimeBuilder) prepareOperations() (*operations.Service, error) {
	cfg, logger := b.cfg, b.logger
	components := &b.components
	database, recordingStore, campaignStore := b.storage.database, b.storage.recordings, b.storage.campaigns
	findingStore, artifactStore, operationStore := b.storage.findings, b.storage.artifacts, b.storage.operations
	learningStore, analysisJobs, llmReports := b.storage.learning, b.storage.analysis, b.storage.reports
	eng, grpcFlow, crawlSvc := b.execution.engine, b.execution.grpc, b.execution.crawler
	grpcSchemas, grpcClient, grpcHistory := b.execution.grpcSchemas, b.execution.grpcClient, b.execution.grpcHistory
	llmRegistry := b.execution.backends
	// Both transports use primary-backed consistent campaign report snapshots.
	operationConfig := operations.Config{RunControls: database.NewRunControlStore(), CancelRun: func(r model.RunControl) {
		switch r.Kind {
		case "http":
			eng.CancelRun(r.ResourceID, r.RunID)
		case "grpc":
			grpcFlow.CancelRun(r.ResourceID)
		case "crawl":
			crawlSvc.CancelRun(r.ResourceID)
		}
	}, Recordings: recordingStore, Campaigns: campaignStore, Runs: campaignStore, Findings: findingStore, Artifacts: artifactStore, Reports: campaignStore, Runner: eng, Crawler: crawlSvc, ArtifactDir: cfg.ArtifactDir, Ledger: operationStore}
	// Stop validation shares the fenced control reserve with durable stop receipts.
	operationConfig.BrowserCapture = b.execution.browserCapture
	operationConfig.StopCampaigns = database
	operationConfig.OnStatisticsError = func(err error) { logger.Error().Err(err).Msg("failed to get recordings for stats") }
	operationConfig.Learning = learningStore
	operationConfig.AnalysisHistory = learningStore
	operationConfig.BatchJobs = analysisJobs
	operationConfig.LLMReports = llmReports
	operationConfig.LLMBackends = llmRegistry.Profiles()
	operationConfig.ResolveLLM = func(id string) (operations.Analyzer, operations.ReportGenerator, error) {
		p, err := llmRegistry.Get(id)
		if err != nil {
			return nil, nil, operations.Fail("LLM_BACKEND_UNAVAILABLE", "selected LLM connection is unknown or disabled", operations.KindUnavailable)
		}
		return triage.NewLLMTriager(p, logger), p, nil
	}
	// Campaign detectors and offline training have independent admission.
	operationConfig.MLPaused = cfg.PauseMLDetectors
	operationConfig.MLOfflinePaused = true
	operationConfig.Embeddings = b.execution.embeddings
	operationConfig.EmbeddingsEnabled = b.execution.embeddingModel.Status().Supported
	operationConfig.PreparedReproduction = eng
	operationConfig.ResponseClusters = db.NewResponseClusterStore(database.DB)
	operationConfig.MLTriage = db.NewMLTriageStore(database.DB)
	// Keep protobuf schemas separate from ordinary HTTP campaign seeds.
	operationConfig.GRPCSchemas = grpcSchemas
	operationConfig.GRPCReplayer = grpcClient
	operationConfig.RunRepeater = eng
	operationConfig.RunInputs = campaignStore
	operationConfig.GRPCExplorer = grpcClient
	operationConfig.GRPCFlow = grpcFlow
	// Reporting reads bounded native metadata directly from one database snapshot.
	operationConfig.GRPCReports = grpcHistory
	operationConfig.OnBackgroundError = func(err error) {
		logger.Error().Err(err).Msg("background operation failed; inspect saved state before retrying")
	}
	operationService, err := operations.New(operationConfig)
	if err != nil {
		return nil, err
	}
	components.Operations = operationService
	if err := b.prepareAutopilotPlanner(operationService); err != nil {
		return nil, err
	}
	return operationService, nil
}
