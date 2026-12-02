package operations

import (
	"context"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/contract"
)

const MaxImportBytes = contract.MaxImportBytes
const MaxOutputBytes = contract.MaxOutputBytes

// Existing adapters retain the same error and identifier API.
type Error = contract.Error

func Fail(code, message string, kind ErrorKind) error { return contract.Fail(code, message, kind) }
func PublicError(err error) *Error                    { return contract.PublicError(err) }
func NormalizeID(id string) (string, error)           { return contract.NormalizeID(id) }
func ValidateID(id string) error                      { return contract.ValidateID(id) }

type RecordingStore interface {
	GetByID(context.Context, string, bool, int) (*model.RecordingSession, error)
	GetByIDs(context.Context, []string) ([]model.RecordingSession, error)
	Upsert(context.Context, model.RecordingSession) (bool, error)
	GetTree(context.Context) ([]model.TreeEntry, error)
}
type CampaignStore interface {
	GetByID(context.Context, string) (*model.Campaign, error)
	Create(context.Context, model.Campaign) error
}

// Stop validation uses reserved storage capacity without acquiring write capabilities.
type CampaignStopReader interface {
	CampaignForStop(context.Context, string) (*model.Campaign, error)
}
type FindingStore interface {
	GetByID(context.Context, string) (*model.Finding, error)
	ListAll(context.Context, string, string, string, *time.Time, int, int) ([]model.Finding, error)
	CountByType(context.Context, string) (map[model.FindingType]int, error)
	EnqueueReproduce(context.Context, string, int) (*model.ReproductionAttempt, error)
	UpdateLLMAnalysis(context.Context, string, []byte) error
}
type ArtifactStore interface {
	GetByFindingID(context.Context, string) (*model.Artifact, error)
}

// PreparedReproductionRunner consumes a fresh private payload copy. It never
// resolves a finding, publication path or mutable campaign as execution input.
type PreparedReproductionRunner interface {
	RunPreparedReproduction(context.Context, model.ArtifactPayload, int) (model.ReproductionResult, error)
}

// Report storage supplies a single consistent snapshot without transport pagination.
type CampaignReportStore interface {
	CampaignReportSnapshot(context.Context, string) (*model.CampaignReportSnapshot, error)
}

// Native gRPC snapshots keep transport counters and private evidence separate.
type GRPCCampaignReportStore interface {
	GRPCCampaignReportSnapshot(context.Context, string) (*model.GRPCCampaignReportSnapshot, error)
}
type Runner interface {
	StartCampaign(context.Context, *model.Campaign) error
	StopCampaign(context.Context, string) error
}
type Crawler interface {
	Activity() []model.TrafficActivity
	Start(context.Context, model.CrawlConfig) (*model.CrawlJob, error)
	Get(context.Context, string) (*model.CrawlJob, error)
	Stop(context.Context, string) (*model.CrawlJob, error)
}
type Analyzer interface {
	AnalyzeEvidence(context.Context, *model.FindingEvidence) (*model.LLMAnalysis, error)
}
