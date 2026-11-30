package engine

import (
	"context"
	"time"

	"github.com/rs/zerolog"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/triage"
)

// Case stores expose no campaign lifecycle or reproduction-job management.
type CaseFindingStore interface {
	findingWriter
	findingIndex
}

type CaseStatisticsWriter interface {
	IncrementTests(context.Context, string, int) error
}

// WorkerConfig bundles dependencies for a Worker.
type WorkerConfig struct {
	RunID               string
	Source              corpus.Source
	OnCorpusError       func(error)
	ID                  int
	CampaignID          string
	BaseURL             string
	Pipeline            *mutate.Pipeline
	SeqMutator          *mutate.SeqMutator
	DependencyInference bool
	Detector            anomaly.Detector
	Triager             *triage.Triager
	Replayer            SessionExecutor
	controlReplay       controlReplayFactory
	Findings            CaseFindingStore
	Artifacts           artifactMetadataWriter
	Campaigns           CaseStatisticsWriter
	ArtifactWriter      func(context.Context, string, []byte) error
	OnPersistenceError  func(error)
	ArtifactDir         string
	AnomalyCfg          model.AnomalyConfig
	TriageCfg           model.TriageConfig
	RecordedStatuses    map[string]int
	BaselineSnapshots   BaselineWriter
	BaselineMaxAge      time.Duration
	ml                  *mlRuntime
	ReqTimeoutMs        int64
	ExtractionRules     []model.ResponseExtractionRule
	IntensityTracker    *IntensityTracker
	FeedbackTracker     *SeedInterestTracker
	Planner             *EndpointPlanner
	execution           *executionTracker
	publication         *artifactPipeline
	findingBatch        *findingBatcher
	completions         *completionQueue
	Logger              zerolog.Logger
}

// NewWorker assembles stages once; processing never passes the full configuration onward.
func NewWorker(cfg WorkerConfig) *Worker {
	logger := cfg.Logger.With().Int("worker", cfg.ID).Logger()
	notifyPersistenceError := cfg.OnPersistenceError
	onPersistenceError := func(err error) {
		logger.Error().Err(err).Msg("evidence persistence failed")
		if notifyPersistenceError != nil {
			notifyPersistenceError(err)
		}
	}
	accounting := &caseAccounting{campaignID: cfg.CampaignID, campaigns: cfg.Campaigns, execution: cfg.execution}
	feedback := &caseFeedback{execution: cfg.execution, intensity: cfg.IntensityTracker, seeds: cfg.FeedbackTracker, planner: cfg.Planner}
	evidence := &caseEvidenceWriter{runID: cfg.RunID, campaignID: cfg.CampaignID, baseURL: cfg.BaseURL,
		anomalyCfg: cfg.AnomalyCfg, extractionRules: cfg.ExtractionRules, ml: cfg.ml, publication: cfg.publication,
		publisher: &artifactPublisher{campaignID: cfg.CampaignID, artifactDir: cfg.ArtifactDir,
			artifacts: cfg.Artifacts, artifactWriter: cfg.ArtifactWriter, completions: cfg.completions, logger: logger}}

	// Finding verification can replay and deduplicate, but cannot publish evidence.
	findingChecks := &findingVerifier{runID: cfg.RunID, campaignID: cfg.CampaignID, baseURL: cfg.BaseURL,
		triager: cfg.Triager, replayer: cfg.Replayer, findings: cfg.Findings,
		anomalyCfg: cfg.AnomalyCfg, triageCfg: cfg.TriageCfg,
		reqTimeoutMs: cfg.ReqTimeoutMs, extractionRules: cfg.ExtractionRules, logger: logger}
	findings := &findingProcessor{verifier: findingChecks,
		publisher: findingPublisher{campaignID: cfg.CampaignID, findings: cfg.Findings, findingBatch: cfg.findingBatch, completions: cfg.completions},
		evidence:  evidence, feedback: feedback, onError: onPersistenceError, logger: logger}

	// Observation has no stores; detection receives only its hit-processing capability.
	return &Worker{source: cfg.Source, onCorpusError: cfg.OnCorpusError, onPersistenceError: onPersistenceError,
		id: cfg.ID, execution: cfg.execution, accounting: accounting, logger: logger,
		preparer: casePreparer{pipeline: cfg.Pipeline, seqMutator: cfg.SeqMutator,
			dependencyInference: cfg.DependencyInference, stopRedirect: cfg.AnomalyCfg.DetectRedirects,
			keepMLControl: cfg.ml != nil, timeout: time.Duration(cfg.ReqTimeoutMs) * time.Millisecond, execution: cfg.execution},
		observer: caseObserver{replayer: cfg.Replayer, baseURL: cfg.BaseURL, extractionRules: cfg.ExtractionRules, feedback: feedback, logger: logger},
		verifier: caseVerifier{campaignID: cfg.CampaignID, baseURL: cfg.BaseURL, detector: cfg.Detector, triager: cfg.Triager,
			replayer: cfg.Replayer, controlReplay: cfg.controlReplay, anomalyCfg: cfg.AnomalyCfg, recordedStatuses: cfg.RecordedStatuses,
			baselineSnapshots: cfg.BaselineSnapshots, baselineMaxAge: cfg.BaselineMaxAge, ml: cfg.ml,
			reqTimeoutMs: cfg.ReqTimeoutMs, extractionRules: cfg.ExtractionRules, hits: findings, logger: logger},
	}
}
