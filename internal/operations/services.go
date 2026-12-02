package operations

import (
	"context"
	"sync"

	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
)

// RecordingService owns recording import, queries, endpoint trees and cURL export.
type RecordingService struct {
	coordinator *coordinator
	cfg         recordingDependencies
}

type recordingDependencies struct {
	Recordings RecordingStore
}

// CampaignService owns campaign preparation, configuration, commands and statistics.
type CampaignService struct {
	cfg         campaignDependencies
	coordinator *coordinator
	backends    campaignBackendValidator
	statistics  campaignStatisticsCache
}

type campaignDependencies struct {
	RunRepeater       CampaignRunRepeater
	RunInputs         RunInputDeleter
	Runs              CampaignRunReader
	Campaigns         CampaignStore
	StopCampaigns     CampaignStopReader
	Findings          campaignFindingCounter
	MLPaused          bool
	OnStatisticsError func(error)
	Recordings        recordingMetadataReader
	Runner            Runner
}

// Campaign queries cannot import traffic, enqueue reproduction or write LLM results.
type campaignFindingCounter interface {
	CountByType(context.Context, string) (map[model.FindingType]int, error)
}
type recordingMetadataReader interface {
	GetByIDs(context.Context, []string) ([]model.RecordingSession, error)
}

// Campaign validation consults capabilities without owning LLM backends.
type campaignBackendValidator interface {
	validateCampaignLLM(cfg model.CampaignConfig) error
}

// FindingService owns finding queries, reproduction and confined evidence reads.
type FindingService struct {
	cfg         findingDependencies
	coordinator *coordinator
}

type findingDependencies struct {
	Runs                 CampaignRunReader
	ArtifactDir          string
	Artifacts            ArtifactStore
	Findings             FindingStore
	PreparedReproduction PreparedReproductionRunner
	MLPaused             bool
}

// AnalysisService owns LLM analysis, batch jobs, history and generated reports.
type AnalysisService struct {
	cfg          analysisDependencies
	coordinator  *coordinator
	backends     analysisBackendRegistry
	campaigns    campaignReader
	findings     analysisEvidenceReader
	admissionsMu sync.Mutex
	admissions   map[string]*llmSubmission
}

type analysisDependencies struct {
	AnalysisHistory   AnalysisStore
	BatchJobs         BatchStore
	Campaigns         CampaignStore
	Findings          FindingStore
	LLMReports        LLMReportStore
	OnBackgroundError func(error)
	Reports           CampaignReportStore
}

// Analysis resolves server-owned backends without depending on campaign control.
type analysisBackendRegistry interface {
	LLMEnabled() bool
	defaultAnalyzer() Analyzer
	hasReportGenerator() bool
	hasResolver() bool
	resolveLLMBackend(id string) (Analyzer, ReportGenerator, error)
}

// Campaign readers cannot start, stop or modify a campaign.
type campaignReader interface {
	Campaign(ctx context.Context, id string) (*model.Campaign, error)
}

// Analysis consumes the same confined evidence view as finding queries.
type analysisEvidenceReader interface {
	Finding(ctx context.Context, id string) (*model.Finding, error)
	findingEvidence(ctx context.Context, f *model.Finding) (*model.FindingEvidence, error)
}

// ReportService owns bounded finding exports and consistent campaign reports.
type ReportService struct {
	cfg         reportDependencies
	coordinator *coordinator
	findings    reportFindingReader
}

type reportDependencies struct {
	ArtifactDir string
	Artifacts   ArtifactStore
	GRPCReports GRPCCampaignReportStore
	Reports     CampaignReportStore
}

// Reports share bounded, redacted finding and artifact reads.
type reportFindingReader interface {
	Artifact(ctx context.Context, findingID string) (*ArtifactView, error)
	ListFindings(ctx context.Context, f FindingFilter) (FindingPage, error)
}

// GRPCService owns native gRPC schema, replay and campaign operations.
type GRPCService struct {
	cfg         grpcDependencies
	coordinator *coordinator
}

type grpcDependencies struct {
	GRPCExplorer GRPCExplorer
	GRPCFlow     GRPCFlow
	GRPCReplayer GRPCReplayer
	GRPCSchemas  GRPCSchemaStore
}

// CrawlService owns crawl validation and lifecycle commands.
type CrawlService struct {
	coordinator *coordinator
	cfg         crawlDependencies
}

type crawlDependencies struct {
	Crawler Crawler
}

// LearningService owns review history and optional ML operations, including paused history.
type LearningService struct {
	cfg          learningDependencies
	coordinator  *coordinator
	capabilities capabilityCache
	campaigns    campaignReader
	findings     learningEvidenceReader
}

type learningDependencies struct {
	ArtifactDir              string
	Artifacts                ArtifactStore
	Campaigns                CampaignStore
	Embeddings               ml.EmbeddingProvider
	EmbeddingsEnabled        bool
	EmbeddingsTimeoutSeconds int
	Findings                 FindingStore
	Learning                 LearningStore
	MLPaused                 bool
	MLOfflinePaused          bool
	MLTriage                 MLTriageStore
	ResponseClusters         ResponseClusterStore
}

// Learning can inspect examples without reproducing or changing findings.
type learningEvidenceReader interface {
	Finding(ctx context.Context, id string) (*model.Finding, error)
	FindingEvidence(ctx context.Context, id string) (*model.FindingEvidence, error)
	findingEvidence(ctx context.Context, f *model.Finding) (*model.FindingEvidence, error)
}

// ProgressService owns bounded progress observation across operation kinds.
type ProgressService struct {
	cfg         progressDependencies
	coordinator *coordinator
	campaigns   campaignReader
	crawls      crawlReader
	findings    findingReader
}

type progressDependencies struct {
	GRPCFlow GRPCFlow
}

// Progress observes crawl state without controlling crawl lifecycle.
type crawlReader interface {
	Crawl(ctx context.Context, id string) (*model.CrawlJob, error)
}

// Progress needs finding state without access to private evidence.
type findingReader interface {
	Finding(ctx context.Context, id string) (*model.Finding, error)
}

// backendRegistry owns server-owned LLM backend selection and capability checks.
type backendRegistry struct {
	cfg backendDependencies
}

type backendDependencies struct {
	Analyzer        Analyzer
	LLMBackends     []model.LLMBackendInfo
	ReportGenerator ReportGenerator
	ResolveLLM      func(string) (Analyzer, ReportGenerator, error)
}
