package engine

import (
	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
	"ffuuzz/internal/stateful"
)

// Resolve one shared sequence frontier before any worker can issue traffic.
func newRunSequenceMutator(cfg model.CampaignConfig, pipeline *mutate.Pipeline, seedCount int) (*mutate.SeqMutator, error) {
	var seqMutator *mutate.SeqMutator
	if cfg.Mutations.Sequence {
		// Inferred sessions must stay within the replay metadata budget after duplication.
		maxSequence := cfg.Mutations.MaxSequenceLen
		if cfg.Mutations.DependencyInference && (maxSequence <= 0 || maxSequence > stateful.MaxSteps) {
			maxSequence = stateful.MaxSteps
		}
		seqMutator = &mutate.SeqMutator{
			EnabledOps:          cfg.Mutations.Seq,
			DependencyInference: cfg.Mutations.DependencyInference,
			MaxExchanges:        maxSequence,
			StepMutator:         pipeline,
		}
		// An empty filter selects legacy or semantic defaults according to inference mode.
		if len(cfg.Mutations.Seq) == 0 {
			seqMutator.EnabledOps = nil
		}
		// One bounded frontier belongs to the campaign and is shared by every worker.
		if cfg.Mutations.StateMachine {
			limits, err := stateful.ResolveExplorationLimits(cfg.Mutations.StateMachineLimits)
			if err == nil {
				if maxSequence > 0 && limits.MaxDepth > maxSequence {
					limits.MaxDepth = maxSequence
				}
				seqMutator.Explorer, err = stateful.NewExplorer(limits, seedCount)
			}
			if err != nil {
				return nil, err
			}
		}
	}

	return seqMutator, nil
}

// Inline dictionaries avoid letting campaign API inputs open arbitrary local files.
func newCampaignPipeline(cfg model.MutationConfig) *mutate.Pipeline {
	d := mutate.NewDictionary()
	d.Merge(cfg.HeaderDictionary, cfg.HeaderEndpointDictionary)
	return mutate.NewPipeline(cfg, mutate.PipelineResources{Dictionary: d})
}
