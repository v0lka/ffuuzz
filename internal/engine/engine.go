// Package engine orchestrates fuzzing campaigns, coordinating workers,
// anomaly detection, triage, and finding persistence.
package engine

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/rs/zerolog"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/traffic"
)

const campaignFinalWriteTimeout = 10 * time.Second

// CampaignStore defines the campaign operations needed by the engine.
type CampaignStore interface {
	RunStore
	UpdateTrafficStats(context.Context, string, model.ExecutionStats) error
	UpdateExecutionStats(context.Context, string, model.ExecutionStats) error
	UpdateStatus(ctx context.Context, id string, oldStatus, newStatus model.CampaignStatus) (bool, error)
	IncrementTests(ctx context.Context, id string, testsDelta int) error
	List(ctx context.Context, statusFilter string, limit, offset int) ([]model.Campaign, error)
}

// FindingStore defines the finding operations needed by the engine.
type FindingStore interface {
	CaseFindingStore
	PendingGroupingStore
	ReproductionStore
}

// ArtifactStore defines the artifact operations needed by the engine.
type ArtifactStore interface {
	SetPublication(context.Context, model.Artifact) error
	GetByFindingID(ctx context.Context, findingID string) (*model.Artifact, error)
}

// Engine orchestrates campaign lifecycle and worker pools.
type Engine struct {
	artifactReader      VerifiedArtifactReader
	build               *model.BuildInfo
	runInputs           RunInputStore
	inputLimits         model.StorageLimits
	campaigns           CampaignStore
	findings            FindingStore
	artifacts           ArtifactStore
	corpus              SeedLoader
	artifactWriter      func(context.Context, string, []byte) error
	artifactBatchWriter func([]artifactio.Publication) []error
	artifactPipeline    model.ArtifactPipelineConfig
	batchFindings       bool
	artifactDir         string
	replayClient        *http.Client
	responseBudget      *replayer.ResponseBudget
	logger              zerolog.Logger

	mu           sync.Mutex
	running      map[string]*campaignRuntime
	completions  *completionQueue
	closing      bool
	campaignWG   sync.WaitGroup // includes startup, final persistence and grouping
	shutdownOnce sync.Once
	shutdownDone chan struct{}

	reproduceCancel       context.CancelFunc
	reproduceWG           sync.WaitGroup
	preparedReproductions map[string]context.CancelFunc // guarded by mu; joined by reproduceWG
	traffic               *campaignTrafficRegistry
	baselineSnapshots     BaselineWriter
	mlPaused              bool
	embeddings            ml.EmbeddingProvider
	resources             *runtimeResources
	network               *traffic.Controller
	payloadResolver       func(string) (mutate.PayloadGenerator, error)
	payloadPreparation    chan struct{}
}

// NewEngine creates an Engine with the given stores, corpus, artifact directory, and logger.
func NewEngine(
	campaigns CampaignStore,
	findings FindingStore,
	artifacts ArtifactStore,
	corpus SeedLoader,
	artifactDir string,
	logger zerolog.Logger,
	options ...EngineOption,
) *Engine {
	engine := &Engine{
		campaigns:          campaigns,
		findings:           findings,
		artifacts:          artifacts,
		corpus:             corpus,
		inputLimits:        model.DefaultStorageLimits(),
		artifactDir:        artifactDir,
		logger:             logger,
		running:            make(map[string]*campaignRuntime),
		responseBudget:     replayer.NewResponseBudget(replayer.DefaultResponseMemory),
		completions:        newCompletionQueue(),
		shutdownDone:       make(chan struct{}),
		resources:          newRuntimeResources(model.DefaultRuntimeLimits()),
		traffic:            newCampaignTrafficRegistry(campaigns, logger),
		artifactPipeline:   model.DefaultArtifactPipelineConfig(),
		payloadPreparation: make(chan struct{}, 1),
	}
	for _, option := range options {
		option(engine)
	}
	// Resolve optional shared admission after all options, independently of their order.
	if engine.network == nil {
		engine.network = traffic.New(engine.resources.limits.MaxWorkers, engine.resources.limits.RPS)
	}
	engine.traffic.global = engine.network.Limiter()
	engine.traffic.acquire = engine.network.Acquire
	engine.traffic.adaptive = engine.resources.limits.AdaptiveRPS
	return engine
}

// StartCampaign transitions the campaign to STARTING, loads seeds, spawns workers,
// and transitions to RUNNING.
func (e *Engine) StartCampaign(ctx context.Context, campaign *model.Campaign) error {
	return e.startCampaign(ctx, campaign, nil)
}

func (e *Engine) startCampaign(ctx context.Context, campaign *model.Campaign, repeated *model.CampaignRunInputs) error {
	// Saved campaigns obey the same extraction contract as newly submitted ones.
	if err := model.ValidateExtractionRules(campaign.Config.ExtractionRules); err != nil {
		return err
	}
	if _, err := campaign.Config.Reproducibility.Duration(); err != nil {
		return err
	}
	if campaign.Config.Reproducibility.RetainInputs && e.runInputs == nil {
		return errors.New("run input persistence is unavailable")
	}
	// Own a canonical campaign identity without modifying the caller's metadata.
	if parsed, err := uuid.Parse(campaign.ID); err == nil {
		copy := *campaign
		copy.ID = parsed.String()
		campaign = &copy
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	frozen, controlled := model.FrozenCampaignInputFromContext(ctx)
	if controlled {
		if repeated != nil || len(campaign.RecordingIDs) != 0 || validateFrozenCampaignInput(campaign.ID, frozen.RecordingIDs, campaign.Config, frozen) != nil {
			return model.ErrInvalidFrozenCampaignInput
		}
	}
	// Reject archived ML settings before reserving workers or changing campaign state.
	if e.mlPaused && campaign.Config.ML.Enabled() {
		return model.ErrMLPaused
	}
	// Direct engine callers obey the same operator contract as REST and MCP.
	if err := mutate.ValidateOperatorSelections(campaign.Config.Mutations); err != nil {
		return err
	}
	if _, err := model.CampaignDuration(campaign.Config.Limits.DurationSec); err != nil {
		return err
	}
	// Keep legacy zero-budget callers working; application entry points require > 0.
	if campaign.Config.Limits.ReqTimeoutMs != 0 {
		if _, err := model.RequestTimeout(campaign.Config.Limits.ReqTimeoutMs); err != nil {
			return err
		}
	}
	// An ordinary launch needs live seeds; frozen and repeated runs bring their own inputs.
	if !controlled && repeated == nil && len(campaign.RecordingIDs) == 0 {
		return model.ErrNoCampaignRecordings
	}
	campaign, run, err := prepareCampaignRun(campaign)
	if err != nil {
		return err
	}
	// Accepted commands already reserved this run and its cancellation capacity.
	if id := model.CampaignRunID(ctx); id != "" {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return fmt.Errorf("invalid accepted run identity: %w", err)
		}
		run.ID = parsed.String()
	}
	run.Build = model.CopyBuildInfo(e.build)
	if controlled {
		run.AlgorithmVersion = model.FrozenCampaignRunAlgorithmVersion
		run.RecordingIDs = append([]string(nil), frozen.RecordingIDs...)
	}
	// Retain the original scheduling identity and link the new attempt to its source.
	if repeated != nil {
		run.Seed = repeated.Run.Seed
		run.SourceRunID = repeated.Run.ID
	}
	workers := campaign.Config.Limits.Workers
	if workers <= 0 {
		workers = 4
	}
	release, err := e.resources.reserve(campaign.ID, workers)
	if err != nil {
		return err
	}
	started := false
	// Register startup before any blocking store call. Shutdown and explicit
	// stop must also cancel a campaign which is still loading its corpus.
	campBase, releaseGuard := traffic.BindHTTPGuardContext(traffic.CopyHTTPGuard(context.Background(), ctx))
	campCtx, cancelCause := context.WithCancelCause(campBase)
	cancel := func() { cancelCause(nil) }
	e.mu.Lock()
	if e.closing || e.running[campaign.ID] != nil {
		e.mu.Unlock()
		cancel()
		releaseGuard()
		release()
		return fmt.Errorf("engine is shutting down")
	}
	active := &campaignRuntime{cancel: cancelCause, run: run, release: release}
	e.running[campaign.ID] = active
	e.campaignWG.Add(1)
	e.mu.Unlock()
	// Preserve the first stop cause while preparation also observes the caller.
	startCtx, cancelStart := context.WithCancelCause(ctx)
	stopStartup := context.AfterFunc(campCtx, func() { cancelStart(context.Cause(campCtx)) })
	defer func() { stopStartup(); cancelStart(nil) }()
	ctx = startCtx
	defer func() {
		if !started {
			cancel()
			releaseGuard()
			e.mu.Lock()
			e.releaseCampaignLocked(campaign.ID, active)
			e.mu.Unlock()
			e.releaseReservation(active)
			e.campaignWG.Done()
		}
	}()
	// Transition CREATED -> STARTING
	err = e.campaigns.BeginRun(ctx, campaign, *run)
	if err != nil {
		// Cancellation may arrive after the database committed STARTING but
		// before its acknowledgement reached the caller.
		e.failCampaign(ctx, campaign.ID, model.CampaignStarting, err)
		return fmt.Errorf("update status to STARTING: %w", err)
	}

	// Prepare one immutable input bundle before exposing RUNNING or issuing target traffic.
	prepared, err := e.prepareRunInputs(ctx, run)
	if err != nil {
		e.failCampaign(ctx, campaign.ID, model.CampaignStarting, err)
		return err
	}
	defer func() {
		if !started {
			_ = prepared.source.Close()
		}
	}()
	// The compact digest identifies exact ordered input bytes without retaining them in memory.
	if err := e.retainRunInputs(ctx, run, prepared); err != nil {
		e.failCampaign(ctx, campaign.ID, model.CampaignStarting, err)
		return err
	}
	// Transition STARTING -> RUNNING
	ok, err := e.transitionCampaign(ctx, campaign.ID, model.CampaignRunning, model.CampaignStarting)
	if err != nil {
		cancel()
		e.failCampaign(ctx, campaign.ID, model.CampaignStarting, fmt.Errorf("transition to RUNNING failed: %w", err))
		return fmt.Errorf("update status to RUNNING: %w", err)
	}
	if !ok {
		cancel()
		e.failCampaign(ctx, campaign.ID, model.CampaignStarting, fmt.Errorf("campaign not in STARTING state"))
		return fmt.Errorf("campaign %s is not in STARTING state", campaign.ID)
	}

	started = true
	go func() {
		defer releaseGuard()
		defer e.campaignWG.Done()
		defer e.releaseReservation(active)
		defer cancel()
		e.runCampaignSource(campCtx, campaign.ID, prepared)
	}()

	return nil
}

func (e *Engine) runCampaignSource(ctx context.Context, campaignID string, prepared *preparedRun) {
	source := prepared.source
	defer func() { _ = source.Close() }()
	e.mu.Lock()
	active := e.running[campaignID]
	if active == nil {
		active = &campaignRuntime{cancel: func(error) {}}
		e.running[campaignID] = active
	}
	e.mu.Unlock()
	defer func() { e.mu.Lock(); e.releaseCampaignLocked(campaignID, active); e.mu.Unlock() }()

	// Admission and terminal state stay with Engine; run assembly gets narrower ports.
	statistics := ExecutionStatsStore(e.campaigns)
	seed := time.Now().UnixNano()
	if active.run != nil {
		statistics = runStatistics{store: e.campaigns, id: active.run.ID}
		seed = active.run.Seed
	}
	assembly := runAssembly{findings: e.findings, artifacts: e.artifacts, campaigns: e.campaigns,
		statistics: statistics, traffic: e.traffic, baselineSnapshots: e.baselineSnapshots,
		embeddings: e.embeddings, artifactDir: e.artifactDir, artifactWriter: e.artifactWriter,
		artifactBatchWriter: e.artifactBatchWriter, artifactPipeline: e.artifactPipeline,
		batchFindings: e.batchFindings, completions: e.completions, responseBudget: e.responseBudget, replayClient: e.replayClient, logger: e.logger}
	running, err := assembly.build(ctx, campaignID, active.runID(), seed, prepared)
	if err != nil {
		e.logger.Error().Err(err).Str("campaign_id", campaignID).Msg("invalid campaign execution settings")
		active.reason = string(model.RunExecutionFailed)
		status := model.CampaignFailed
		if ctx.Err() != nil {
			status, active.reason = model.CampaignStopped, string(model.RunInterruptionReason(ctx))
		}
		finalCtx, cancel := context.WithTimeout(context.Background(), campaignFinalWriteTimeout)
		defer cancel()
		if err := e.completeCampaign(finalCtx, campaignID, active, status, model.CampaignRunning, model.CampaignStopping); err != nil {
			e.logger.Error().Err(err).Str("campaign_id", campaignID).Msg("terminal campaign state pending retry")
		}
		return
	}
	defer running.close()
	e.mu.Lock()
	active.execution = running.execution
	e.mu.Unlock()

	// Producers and evidence consumers finish before durable terminal state is acknowledged.
	generated := running.execute()
	status, reason := running.outcome(ctx, generated)
	active.reason = reason
	finalCtx, cancelFinal := context.WithTimeout(context.Background(), campaignFinalWriteTimeout)
	defer cancelFinal()
	if err := e.completeCampaign(finalCtx, campaignID, active, status, model.CampaignRunning, model.CampaignStopping); err != nil {
		running.scheduler.logger.Error().Err(err).Msg("terminal campaign state pending retry")
	}
	groupCampaignFindings(finalCtx, campaignID, e.findings, running.scheduler.logger)
}

// StopCampaign cancels a running campaign.
func (e *Engine) StopCampaign(ctx context.Context, id string) error {
	// Internal legacy IDs stay supported; UUID aliases address one active campaign.
	if parsed, err := uuid.Parse(id); err == nil {
		id = parsed.String()
	}
	e.mu.Lock()
	active, ok := e.running[id]
	e.mu.Unlock()

	if !ok {
		return fmt.Errorf("campaign %s is not running", id)
	}

	// Deliver cancellation before any status write can wait on storage.
	active.cancel(model.ErrRunUserStopped)
	e.mu.Lock()
	pending := active.pending
	e.mu.Unlock()
	if pending {
		return e.completions.FlushKey(ctx, "campaign:"+id)
	}

	// Transition to STOPPING
	_, err := e.transitionCampaign(ctx, id, model.CampaignStopping, model.CampaignRunning, model.CampaignStarting)
	if err != nil {
		e.logger.Warn().Err(err).Str("campaign_id", id).Msg("status transition to STOPPING failed")
	}

	return nil
}

// ShutdownWriteBudget is the minimum SQL window for final campaign writes.
func (e *Engine) ShutdownWriteBudget() time.Duration { return campaignFinalWriteTimeout }

// StopAll cancels all running campaigns. Used during graceful shutdown.
func (e *Engine) StopAll(ctx context.Context) error {
	e.mu.Lock()
	e.closing = true
	if e.reproduceCancel != nil {
		e.reproduceCancel()
	}
	for _, cancel := range e.preparedReproductions {
		cancel()
	}
	ids := make([]string, 0, len(e.running))
	for k, v := range e.running {
		ids = append(ids, k)
		v.cancel(model.ErrRunRuntimeShutdown)
	}
	e.mu.Unlock()

	for _, id := range ids {
		if _, err := e.transitionCampaign(ctx, id, model.CampaignStopping, model.CampaignRunning); err != nil {
			e.logger.Warn().Err(err).Str("campaign_id", id).Msg("status transition to STOPPING failed during shutdown")
		}
	}
	// Add is serialized with closing, so Wait cannot race a new startup.
	e.shutdownOnce.Do(func() {
		go func() {
			e.campaignWG.Wait()
			e.reproduceWG.Wait()
			// The runtime's pool outlives all replay work, including confirmations.
			if e.replayClient != nil {
				e.replayClient.CloseIdleConnections()
			}
			close(e.shutdownDone)
		}()
	})
	select {
	case <-e.shutdownDone:
		return e.completions.Drain(ctx)
	case <-ctx.Done():
		return ctx.Err()
	}
}

// IsRunning checks if a campaign is currently managed by the engine.
func (e *Engine) IsRunning(id string) bool {
	if parsed, err := uuid.Parse(id); err == nil {
		id = parsed.String()
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	_, ok := e.running[id]
	return ok
}

// RecoverStuckCampaigns scans the database for campaigns that are stuck in a
// non-terminal state (STARTING, RUNNING, STOPPING) because the process was
// interrupted before they could reach a terminal state. It transitions each
// stuck campaign to STOPPED so they can be restarted or inspected.
// RecoverySummary counts only transitions acknowledged by storage.
type RecoverySummary struct{ Inspected, Recovered int }

func (e *Engine) RecoverStuckCampaigns(ctx context.Context) (RecoverySummary, error) {
	var summary RecoverySummary
	const pageSize = 100
	for _, status := range []model.CampaignStatus{model.CampaignStarting, model.CampaignRunning, model.CampaignStopping} {
		for {
			if err := ctx.Err(); err != nil {
				return summary, err
			}
			campaigns, err := e.campaigns.List(ctx, string(status), pageSize, 0)
			if err != nil {
				return summary, fmt.Errorf("list interrupted campaigns: %w", err)
			}
			for _, c := range campaigns {
				summary.Inspected++
				var changed bool
				var err error
				if c.ActiveRunID != "" {
					err = e.campaigns.CompleteRun(ctx, c.ActiveRunID, model.CampaignStopped, c.Execution, string(model.RunProcessInterrupted))
					changed = err == nil
				} else {
					changed, err = e.transitionCampaign(ctx, c.ID, model.CampaignStopped, status)
				}
				if err != nil {
					return summary, fmt.Errorf("recover interrupted campaign: %w", err)
				}
				if !changed {
					return summary, fmt.Errorf("interrupted campaign changed during recovery")
				}
				summary.Recovered++
			}
			// Successful transitions disappear from this status; never advance an offset.
			if len(campaigns) < pageSize {
				break
			}
		}
	}
	return summary, nil
}

// Compare expected states in order; only CAS conflicts permit another source state.
func (e *Engine) transitionCampaign(ctx context.Context, id string, target model.CampaignStatus, from ...model.CampaignStatus) (bool, error) {
	for _, status := range from {
		if !status.CanTransitionTo(target) {
			return false, fmt.Errorf("invalid campaign transition: %s -> %s", status, target)
		}
		ok, err := e.campaigns.UpdateStatus(ctx, id, status, target)
		if ok && err == nil {
			return true, nil
		}
		if err != nil {
			return false, err
		}
	}
	return false, nil
}

func (e *Engine) failCampaign(ctx context.Context, id string, fromStatus model.CampaignStatus, reason error) {
	canceled := ctx.Err() != nil
	interruption := model.RunInterruptionReason(ctx)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	e.logger.Error().Err(reason).Str("campaign_id", id).Msg("campaign failed")
	target := model.CampaignFailed
	if canceled {
		target = model.CampaignStopped
	}
	e.mu.Lock()
	active := e.running[id]
	e.mu.Unlock()
	if active != nil {
		active.reason = string(model.RunStartupFailed)
		if canceled {
			active.reason = string(interruption)
		}
		if err := e.completeCampaign(ctx, id, active, target, fromStatus, model.CampaignStopping); err != nil {
			e.logger.Warn().Msg("startup completion pending retry")
		}
	}

}

// StartReproduceWorker spawns the background reproduce-finding poller.
func (e *Engine) StartReproduceWorker(ctx context.Context) {
	rCtx, cancel := context.WithCancel(ctx)

	e.mu.Lock()
	if e.closing || e.reproduceCancel != nil {
		e.mu.Unlock()
		cancel()
		return
	}
	e.reproduceCancel = cancel
	e.reproduceWG.Add(2)
	e.mu.Unlock()

	// Completion retry is independent of a slow target replay.
	go func() {
		defer e.reproduceWG.Done()
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-rCtx.Done():
				return
			case <-ticker.C:
				_ = e.completions.Flush(rCtx)
			}
		}
	}()
	w := NewReproduceWorker(e.findings, e.artifacts, e.artifactDir, e.logger)
	w.artifactReader = e.artifactReader
	w.replayClient = e.replayClient
	w.responseBudget = e.responseBudget
	w.mlPaused = e.mlPaused
	w.embeddings = e.embeddings
	w.trafficForCampaign = e.traffic.forReproduce
	w.completions = e.completions
	go func() {
		defer e.reproduceWG.Done()
		w.Run(rCtx)
	}()
}
