package mcp

import (
	"context"

	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

// Keep transport-owned ports narrow; CLI supplies their implementations.
type analysisOps interface {
	CancelLLMReport(ctx context.Context, id string) (*model.LLMReport, error)
	LLMReport(ctx context.Context, id string) (*model.LLMReport, error)
	LLMReportHistory(ctx context.Context, campaign string, limit, offset int) ([]model.LLMReport, error)
	ReportGenerationEnabled() bool
	StartLLMReport(ctx context.Context, campaign, key string, in model.LLMReportInput) (*model.LLMReport, error)
	SubmitFindingAnalysis(ctx context.Context, key string, args any, findingID string) (*operations.Operation, error)
}

type backendsOps interface {
	LLMEnabled() bool
}

type campaignCommands interface {
	SubmitRunRepeat(context.Context, operations.RepeatRunAction) (*operations.Operation, error)
	DeleteRunInputs(context.Context, string, string) error
	SubmitCampaignCreate(context.Context, operations.CreateCampaignAction) (*operations.Operation, error)
	SubmitCampaignStart(context.Context, operations.CampaignAction) (*operations.Operation, error)
	SubmitCampaignStop(context.Context, operations.CampaignAction) (*operations.Operation, error)
}

type campaignQueries interface {
	Campaign(ctx context.Context, id string) (*model.Campaign, error)
	CampaignStatus(ctx context.Context, id string) (*operations.CampaignStatus, error)
}

type crawlOps interface {
	Crawl(ctx context.Context, id string) (*model.CrawlJob, error)
	SubmitCrawlStart(context.Context, operations.CrawlAction) (*operations.Operation, error)
	SubmitCrawlStop(context.Context, operations.CrawlStopAction) (*operations.Operation, error)
}

type findingOps interface {
	Artifact(ctx context.Context, findingID string) (*operations.ArtifactView, error)
	FindingDetail(ctx context.Context, id string) (*operations.FindingDetail, error)
	ListFindings(ctx context.Context, f operations.FindingFilter) (operations.FindingPage, error)
	Reproduce(ctx context.Context, id string, runs int) (string, error)
}

type gRPCOps interface {
	DiscoverGRPC(ctx context.Context, in operations.GRPCDiscoveryAction) (*operations.Operation, error)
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
	LookupRequest(ctx context.Context, key, kind string, args any) (*operations.Operation, error)
	Operation(ctx context.Context, id string) (*operations.Operation, error)
	Submit(ctx context.Context, key, kind string, args any, run func(context.Context) (string, error)) (*operations.Operation, error)
	SubmitResult(ctx context.Context, key, kind string, args any, run func(context.Context) (string, any, error)) (*operations.Operation, error)
}

type progressOps interface {
	WatchProgress(ctx context.Context, in operations.ProgressInput, emit func(context.Context, operations.ProgressSnapshot) error) (operations.ProgressResult, error)
}

type recordingOps interface {
	SubmitRecordingImport(context.Context, string, any, operations.ImportInput) (*operations.Operation, error)
	Recording(ctx context.Context, id string) (*model.RecordingSession, error)
	Tree(ctx context.Context, limit, offset int) (operations.TreePage, error)
}

type reportOps interface {
	CampaignReportForModel(ctx context.Context, in operations.CampaignReportInput) (*findingreport.Export, error)
	Export(ctx context.Context, in operations.ExportInput) (*findingreport.Export, error)
}
