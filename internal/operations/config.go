package operations

import (
	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
)

// Config is the compatibility input for the CLI composition root.
type Config struct {
	BrowserCapture  ManualBrowser
	MLPaused        bool
	MLOfflinePaused bool
	RunControls     RunControls
	CancelRun       func(model.RunControl)

	GRPCSchemas              GRPCSchemaStore
	GRPCReplayer             GRPCReplayer
	GRPCFlow                 GRPCFlow
	GRPCExplorer             GRPCExplorer
	Recordings               RecordingStore
	Campaigns                CampaignStore
	StopCampaigns            CampaignStopReader
	RunRepeater              CampaignRunRepeater
	RunInputs                RunInputDeleter
	Runs                     CampaignRunReader
	Findings                 FindingStore
	Artifacts                ArtifactStore
	PreparedReproduction     PreparedReproductionRunner
	Reports                  CampaignReportStore
	GRPCReports              GRPCCampaignReportStore
	Runner                   Runner
	Crawler                  Crawler
	Analyzer                 Analyzer
	ReportGenerator          ReportGenerator
	ResolveLLM               func(string) (Analyzer, ReportGenerator, error)
	LLMBackends              []model.LLMBackendInfo
	LLMReports               LLMReportStore
	Learning                 LearningStore
	AnalysisHistory          AnalysisStore
	BatchJobs                BatchStore
	ResponseClusters         ResponseClusterStore
	MLTriage                 MLTriageStore
	Embeddings               ml.EmbeddingProvider
	EmbeddingsEnabled        bool
	EmbeddingsTimeoutSeconds int
	ArtifactDir              string
	Ledger                   Ledger
	OnBackgroundError        func(error)
	OnStatisticsError        func(error)
}
