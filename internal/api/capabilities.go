package api

import (
	"context"
	"io"

	"ffuuzz/internal/curlexport"
	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

// Keep transport-owned ports narrow; CLI supplies their implementations.
type analysisOps interface {
	Analyses(ctx context.Context, id string, limit, offset int) ([]model.AnalysisRun, error)
	AnalysisInput(ctx context.Context, findingID, analysisID string) (*model.AnalysisRun, error)
	AnalyzeFinding(ctx context.Context, id string) (*model.LLMAnalysis, error)
	BatchJob(ctx context.Context, id string) (*model.AnalysisJob, error)
	BatchJobItems(ctx context.Context, id string, limit, offset int) ([]model.AnalysisJobItem, error)
	BatchJobs(ctx context.Context, campaign string, limit, offset int) ([]model.AnalysisJob, error)
	CancelAnalysisBatch(ctx context.Context, id string) (*model.AnalysisJob, error)
	CancelLLMReport(ctx context.Context, id string) (*model.LLMReport, error)
	LLMReport(ctx context.Context, id string) (*model.LLMReport, error)
	LLMReportHistory(ctx context.Context, campaign string, limit, offset int) ([]model.LLMReport, error)
	RetryAnalysisBatch(ctx context.Context, id, key string) (*model.AnalysisJob, error)
	StartAnalysisBatch(ctx context.Context, campaign, key string, in model.AnalysisBatchInput) (*model.AnalysisJob, error)
	StartLLMReport(ctx context.Context, campaign, key string, in model.LLMReportInput) (*model.LLMReport, error)
}

type backendsOps interface {
	LLMBackends() []model.LLMBackendInfo
	ValidateCampaignLLMConfig(cfg model.CampaignConfig) error
}

type campaignCommands interface {
	SubmitRunRepeat(context.Context, operations.RepeatRunAction) (*operations.Operation, error)
	DeleteRunInputs(context.Context, string, string) error
	AddCampaignRecordings(ctx context.Context, id string, filter operations.CampaignRecordingFilter) (int, error)
	SubmitCampaignCreate(context.Context, operations.CreateCampaignAction) (*operations.Operation, error)
	EditCampaign(ctx context.Context, id string, in operations.EditCampaignInput) (*model.Campaign, error)
	SubmitQuickCampaignCreate(context.Context, operations.QuickCreateCampaignAction) (*operations.Operation, error)
	SubmitCampaignStart(context.Context, operations.CampaignAction) (*operations.Operation, error)
	SubmitCampaignStop(context.Context, operations.CampaignAction) (*operations.Operation, error)
}

type campaignQueries interface {
	CampaignRuns(context.Context, string, int, int) ([]model.CampaignRun, error)
	CampaignRun(context.Context, string, string) (*model.CampaignRun, error)
	Campaign(ctx context.Context, id string) (*model.Campaign, error)
	CampaignStatistics(ctx context.Context, id string) (*model.CampaignStats, error)
}

type crawlOps interface {
	SubmitCrawlStart(context.Context, operations.CrawlAction) (*operations.Operation, error)
	Crawl(ctx context.Context, id string) (*model.CrawlJob, error)
	StopCrawl(ctx context.Context, id string) (*model.CrawlJob, error)
}

type findingOps interface {
	FindingOccurrences(context.Context, string, int, int) ([]model.FindingOccurrence, error)
	Finding(ctx context.Context, id string) (*model.Finding, error)
	FindingArtifactData(ctx context.Context, id string) ([]byte, error)
	FindingCURL(ctx context.Context, id string, selection operations.CURLSelection) (*curlexport.Export, error)
	FindingEvidence(ctx context.Context, id string) (*model.FindingEvidence, error)
	QueryFindings(ctx context.Context, f operations.FindingFilter) ([]model.Finding, error)
	Reproduce(ctx context.Context, id string, runs int) (string, error)
}

type gRPCOps interface {
	DiscoverGRPC(ctx context.Context, in operations.GRPCDiscoveryAction) (*operations.Operation, error)
	GRPCDetail(ctx context.Context, kind, id string, raw bool) (*operations.GRPCDetailView, error)
	GRPCObject(ctx context.Context, kind, id string) (any, error)
	GRPCSchema(ctx context.Context, id string, limit, offset int) (*operations.GRPCSchemaView, error)
	ImportProto(ctx context.Context, in grpcschema.Input) (*operations.ProtoImportResult, error)
	ListGRPC(ctx context.Context, in operations.GRPCPage) (any, error)
	ReplayGRPCRecording(ctx context.Context, in operations.GRPCRecordingAction) (*operations.Operation, error)
	ReproduceGRPC(ctx context.Context, in operations.GRPCIDAction) (*operations.Operation, error)
	StartGRPCCampaign(ctx context.Context, in operations.GRPCCampaignAction) (*operations.Operation, error)
	StartGRPCReplay(ctx context.Context, in operations.GRPCReplayAction) (*operations.Operation, error)
	StopGRPCCampaign(ctx context.Context, in operations.GRPCStopAction) (*operations.Operation, error)
}

type jobsOps interface {
	Operation(ctx context.Context, id string) (*operations.Operation, error)
}

type learningOps interface {
	ClusterResponses(ctx context.Context, campaign string, in model.ResponseClusterInput) (*model.ResponseClusterRun, error)
	Dataset(ctx context.Context, id string, limit, offset int) ([]model.DatasetExample, error)
	FindingFeatures(ctx context.Context, id string) (*model.FindingFeatures, error)
	MLCapabilities(ctx context.Context) model.MLCapabilities
	MLTriageModel(ctx context.Context, id string) (*model.MLTriageModelRecord, error)
	MLTriageModels(ctx context.Context, campaign string, limit, offset int) ([]model.MLTriageModelRecord, error)
	MLTriageRun(ctx context.Context, id string) (*model.MLTriageRun, error)
	MLTriageRunItems(ctx context.Context, id string, limit, offset int) ([]model.MLTriageRunItem, error)
	MLTriageRuns(ctx context.Context, campaign string, limit, offset int) ([]model.MLTriageRun, error)
	ResponseCluster(ctx context.Context, id string) (*model.ResponseClusterRun, error)
	ResponseClusterItems(ctx context.Context, id string, limit, offset int) ([]model.ResponseClusterItem, error)
	ResponseClusterRuns(ctx context.Context, campaign string, limit, offset int) ([]model.ResponseClusterRun, error)
	ReviewFinding(ctx context.Context, id string, in operations.ReviewInput) (*model.FindingReview, error)
	Reviews(ctx context.Context, id string, limit, offset int) ([]model.FindingReview, error)
	RunMLTriage(ctx context.Context, campaign string, in model.MLTriageRunInput) (*model.MLTriageRun, error)
	TrainMLTriage(ctx context.Context, campaign string, in model.MLTriageTrainingInput) (*model.MLTriageModelRecord, error)
}

type recordingOps interface {
	BeginRecordingImport(context.Context) (context.Context, func(), error)
	RecordingEntries(context.Context, string, int, int, int) (*operations.RecordingEntryPage, error)
	DeleteRecording(ctx context.Context, id string) error
	DeleteRecordingsByPrefix(ctx context.Context, in operations.RecordingPrefixInput) (int64, error)
	ImportPrepared(ctx context.Context, rows []model.RecordingSession, meta operations.ImportResult) (operations.ImportResult, error)
	RecordingCURL(ctx context.Context, id string, selection operations.CURLSelection) (*curlexport.Export, error)
	RecordingDetail(ctx context.Context, id string, includeEntries bool, maxBodyBytes int) (*model.RecordingSession, error)
	ClassifyRecording(context.Context, string, operations.RecordingKindInput) (*model.RecordingSession, error)
	RecordingTree(ctx context.Context) ([]operations.RecordingOrigin, error)
	RecordingTreePage(context.Context, int, int) (operations.RecordingTreePage, error)
	Recordings(ctx context.Context, in operations.RecordingFilterInput, limit, offset int) ([]model.RecordingSession, error)
	WriteRecordingsExport(ctx context.Context, out io.Writer, in operations.RecordingFilterInput) error
}

type reportOps interface {
	CampaignReport(ctx context.Context, in operations.CampaignReportInput) (*findingreport.Export, error)
	Export(ctx context.Context, in operations.ExportInput) (*findingreport.Export, error)
}
