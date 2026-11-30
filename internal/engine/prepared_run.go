package engine

import (
	"context"
	"fmt"

	"ffuuzz/internal/corpus"
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
)

// SeedLoader reads only the accepted run selection, never mutable campaign settings.
type SeedLoader interface {
	OpenSource(context.Context, []string, func(model.RecordingSession) error) (corpus.Source, error)
}

// preparedRun owns sealed inputs; workers receive them only after all planning succeeds.
type preparedRun struct {
	config           model.CampaignConfig
	source           corpus.Source
	pipeline         *mutate.Pipeline
	recordedStatuses map[string]int
	planner          *EndpointPlanner
}

func (e *Engine) prepareRunInputs(ctx context.Context, run *model.CampaignRun) (_ *preparedRun, err error) {
	ready := false
	// Stream a fixed corpus once. Planning uses its compact index; payloads
	// are borrowed only by active workers, outside their target HTTP budget.
	cfg := run.Config
	pipeline := newCampaignPipeline(cfg.Mutations)
	llmPlan, err := mutate.NewLLMPlanBuilder(cfg.Mutations.LLM, cfg.Mutations.MaxBodyLen)
	if err != nil {
		return nil, err
	}
	observe := func(session model.RecordingSession) error {
		llmPlan.Observe(session)
		if dict := pipeline.Dict(); dict != nil {
			dict.ExtractFromTraffic([]model.RecordingSession{session})
		}
		return nil
	}
	var source corpus.Source
	var storedPlan []byte
	var frozenTargets []ExchangeRef
	frozen, controlled := model.FrozenCampaignInputFromContext(ctx)
	if controlled {
		if run.SourceRunID != "" || validateFrozenCampaignInput(run.CampaignID, run.RecordingIDs, cfg, frozen) != nil {
			return nil, model.ErrInvalidFrozenCampaignInput
		}
		source, frozenTargets, err = e.frozenCampaignSource(ctx, frozen, observe)
	} else if run.SourceRunID != "" {
		source, storedPlan, err = e.retainedSource(ctx, run, observe)
	} else {
		source, err = e.corpus.OpenSource(ctx, run.RecordingIDs, observe)
	}
	if err != nil {
		return nil, fmt.Errorf("load seeds: %w", err)
	}
	defer func() {
		if !ready {
			_ = source.Close()
		}
	}()
	seeds := source.Index()
	if len(seeds) == 0 {
		return nil, fmt.Errorf("campaign %s has no recording sessions", run.CampaignID)
	}
	// Finish and validate the bounded plan before allowing any target traffic.
	if cfg.Mutations.LLM.Enabled && run.SourceRunID != "" {
		plan, restoreErr := llmPlan.Restore(storedPlan)
		if restoreErr != nil {
			return nil, restoreErr
		}
		pipeline.SetLLMPlan(plan)
	} else if cfg.Mutations.LLM.Enabled {
		if err := e.prepareLLMMutations(ctx, llmPlan, pipeline, cfg.LLMBackend); err != nil {
			return nil, err
		}
	}

	// Build endpoint planner. This must succeed before any worker is started
	// because workers depend on the planner for targeted exchange selection.
	var planner *EndpointPlanner
	if controlled {
		planner, err = NewTargetedEndpointPlanner(seeds, cfg.Limits.EndpointWeights, cfg.Limits.MinTestsPerEndpoint, run.Seed, frozenTargets)
	} else {
		planner, err = NewEndpointPlanner(seeds, cfg.Limits.EndpointWeights, cfg.Limits.MinTestsPerEndpoint, run.Seed)
	}
	if err != nil {
		return nil, fmt.Errorf("build endpoint planner: %w", err)
	}

	ready = true
	return &preparedRun{config: cfg, source: source, pipeline: pipeline, recordedStatuses: corpus.RecordedStatuses(seeds), planner: planner}, nil
}
