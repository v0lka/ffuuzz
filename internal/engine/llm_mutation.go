package engine

import (
	"context"
	"errors"

	"ffuuzz/internal/mutate"
)

// Resolve the accepted server-owned backend before preparing any payloads.
func WithLLMBackendResolver(resolve func(string) (mutate.PayloadGenerator, error)) EngineOption {
	return func(e *Engine) { e.payloadResolver = resolve }
}

// Bound concurrent preparation separately from replay workers and HTTP limits.
func (e *Engine) prepareLLMMutations(ctx context.Context, builder *mutate.LLMPlanBuilder, pipeline *mutate.Pipeline, backend string) error {
	ctx, cancel := context.WithTimeout(ctx, builder.PreparationTimeout())
	defer cancel()
	var generator mutate.PayloadGenerator
	if e.payloadResolver != nil {
		var err error
		generator, err = e.payloadResolver(backend)
		if err != nil {
			return errors.New("selected LLM mutation backend is unavailable")
		}
	}
	if generator == nil {
		return errors.New("LLM mutation provider is unavailable")
	}
	select {
	case e.payloadPreparation <- struct{}{}:
		defer func() { <-e.payloadPreparation }()
	case <-ctx.Done():
		return ctx.Err()
	}
	plan, err := builder.Prepare(ctx, generator)
	if err != nil {
		return err
	}
	pipeline.SetLLMPlan(plan)
	return nil
}
