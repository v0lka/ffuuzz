package engine

import (
	"context"
	"math/rand"
	"net/http"
	"time"

	"github.com/rs/zerolog"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/triage"
)

// Assembly receives case persistence ports, without campaign lifecycle commands.
type runAssembly struct {
	findings            CaseFindingStore
	artifacts           artifactMetadataWriter
	campaigns           CaseStatisticsWriter
	statistics          ExecutionStatsStore
	traffic             *campaignTrafficRegistry
	baselineSnapshots   BaselineWriter
	embeddings          ml.EmbeddingProvider
	artifactDir         string
	replayClient        *http.Client
	responseBudget      *replayer.ResponseBudget
	artifactWriter      func(context.Context, string, []byte) error
	completions         *completionQueue
	artifactBatchWriter func([]artifactio.Publication) []error
	artifactPipeline    model.ArtifactPipelineConfig
	batchFindings       bool
	logger              zerolog.Logger
}

func (a runAssembly) build(parent context.Context, campaignID, runID string, seed int64, prepared *preparedRun) (*campaignExecution, error) {
	cfg, source, pipeline, planner := prepared.config, prepared.source, prepared.pipeline, prepared.planner
	seeds := source.Index()
	duration, err := model.CampaignDuration(cfg.Limits.DurationSec)
	if err != nil {
		return nil, err
	}
	// One execution scope owns cancellation, queues and their final drain order.
	ctx, cancelWork := context.WithCancel(parent)
	cancelDeadline := func() {}
	if duration > 0 {
		ctx, cancelDeadline = context.WithTimeout(ctx, duration)
	}
	seqMutator, err := newRunSequenceMutator(cfg, pipeline, len(seeds))
	if err != nil {
		cancelDeadline()
		cancelWork()
		return nil, err
	}
	running := &campaignExecution{ctx: ctx, cancel: cancelWork, cancelDeadline: cancelDeadline, source: source}
	logger := a.logger.With().Str("campaign_id", campaignID).Logger()
	intensityTracker := NewIntensityTracker()
	pipeline.SetIntensityCallback(func(prefix string) float64 {
		return intensityTracker.GetMultiplier(prefix)
	})

	feedbackTracker := NewSeedInterestTracker()

	detector := anomaly.NewMultiDetector(cfg.Anomaly, logger)
	triager := triage.NewTriager()
	rep := replayer.New(a.replayClient, logger)
	rep.Requests = pipeline.RequestLimits()
	if a.responseBudget != nil {
		rep.Responses = a.responseBudget
	}

	extractionRules := replayExtractionRules(cfg.ExtractionRules)

	// All request paths share the same campaign policy: candidates, preparation,
	// live controls, confirmation, redirects and transport retries.
	traffic, releaseTraffic := a.traffic.forCampaign(campaignID, cfg.Limits.RPS)
	running.releaseTraffic = releaseTraffic
	// Primary counters always start at zero; pacing history belongs to the campaign.
	execution := &executionTracker{stats: model.ExecutionStats{Available: true}, rateSnapshot: traffic.tracker.rateSnapshot, trendSnapshot: traffic.tracker.trendSnapshot}
	policy := *traffic.policy
	policy.Observe = func(event replayer.RequestEvent) { traffic.tracker.request(event); execution.request(event) }
	statsStore := a.statistics
	finishExecution := persistExecutionStats(statsStore, campaignID, execution, logger)
	// Share clean baseline models across workers, releasing them at campaign end.
	mlState := newMLRuntime(cfg.ML, cfg.Baseline.MaxAge(), a.embeddings)
	if mlState != nil {
		execution.setML(mlState)
	}
	if seqMutator != nil && seqMutator.Explorer != nil {
		execution.setStateExploration(seqMutator.Explorer.Stats)
	}
	execution.setCorpusSource(source)
	// Capture primary-run history without depending on connected dashboard clients.
	execution.beginVisualization(source.Index(), time.Now())
	rep.Traffic = &policy
	// Normal completion checks the flush error before publishing terminal status.
	running.execution = execution
	running.finishStats = finishExecution
	var publication *artifactPipeline
	if a.artifactPipeline.Enabled {
		// Keep only publisher dependencies here: the queue must not retain
		// replay workers, borrowed sessions, dictionaries or triage state.
		publisher := &artifactPublisher{campaignID: campaignID, artifactDir: a.artifactDir, artifactWriter: a.artifactWriter, artifacts: a.artifacts, completions: a.completions, logger: logger}
		var publishBatch func([]artifactJob) []error
		if a.artifactBatchWriter != nil {
			publishBatch = func(jobs []artifactJob) []error { return publisher.publishArtifactBatch(jobs, a.artifactBatchWriter) }
		}
		publication = newArtifactPipeline(a.artifactPipeline, publisher.publishArtifact, func(err error) {
			running.fail(err)
			logger.Error().Err(err).Msg("evidence persistence failed")
		}, publishBatch)
		execution.setArtifactPipeline(publication)
	}

	// Each campaign coalesces only its own writers and drains before completion.
	var findingBatch *findingBatcher
	if store, ok := a.findings.(findingBatchStore); ok && a.batchFindings {
		findingBatch = newFindingBatcher(store)
	}

	numWorkers := cfg.Limits.Workers
	if numWorkers <= 0 {
		numWorkers = 4
	}
	taskQueue := newTaskQueue(numWorkers, numWorkers*2)

	running.worker = WorkerConfig{
		CampaignID:          campaignID,
		RunID:               runID,
		BaseURL:             cfg.Target.BaseURL,
		Pipeline:            pipeline,
		SeqMutator:          seqMutator,
		DependencyInference: cfg.Mutations.DependencyInference,
		Detector:            detector,
		Triager:             triager,
		Replayer:            rep,
		controlReplay:       newControlReplayFactory(rep),
		Findings:            a.findings,
		Artifacts:           a.artifacts,
		completions:         a.completions,
		Campaigns:           a.campaigns,
		ArtifactDir:         a.artifactDir,
		ArtifactWriter:      a.artifactWriter,
		OnPersistenceError:  running.fail,
		OnCorpusError:       running.fail,
		Source:              source,
		publication:         publication,
		findingBatch:        findingBatch,
		AnomalyCfg:          cfg.Anomaly,
		TriageCfg:           cfg.Triage,
		RecordedStatuses:    prepared.recordedStatuses,
		BaselineSnapshots:   a.baselineSnapshots,
		ml:                  mlState,
		BaselineMaxAge:      cfg.Baseline.MaxAge(),
		ReqTimeoutMs:        cfg.Limits.ReqTimeoutMs,
		ExtractionRules:     extractionRules,
		IntensityTracker:    intensityTracker,
		FeedbackTracker:     feedbackTracker,
		Planner:             planner,
		execution:           execution,
		Logger:              logger,
	}
	running.queue = taskQueue
	running.workers = numWorkers
	running.publication = publication
	running.findingBatch = findingBatch
	explorationOnly := len(cfg.Mutations.Seq) == 0 || len(cfg.Mutations.Seq) == 1 && cfg.Mutations.Seq[0] == "state_explore"
	running.scheduler = runScheduler{limits: cfg.Limits, explorationOnly: explorationOnly, seeds: seeds, rng: rand.New(rand.NewSource(seed)),
		sequence: seqMutator, planner: planner, feedback: feedbackTracker, execution: execution, logger: logger}
	return running, nil
}
