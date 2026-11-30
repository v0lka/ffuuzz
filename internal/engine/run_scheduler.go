package engine

import (
	"context"
	"math/rand"

	"github.com/rs/zerolog"

	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
)

// The scheduler owns random decisions and admission, never replay or persistence.
type runScheduler struct {
	limits          model.CampaignLimits
	explorationOnly bool
	seeds           []model.RecordingSession
	rng             *rand.Rand
	sequence        *mutate.SeqMutator
	planner         *EndpointPlanner
	feedback        *SeedInterestTracker
	execution       *executionTracker
	logger          zerolog.Logger
}

func (s *runScheduler) generate(ctx context.Context, queue *taskQueue, workers int) (testsGenerated int) {
	defer queue.Close()
	// Wire decoding resolves legacy settings before endpoint-aware scheduling.
	seqShare := s.limits.SequenceShare
	if s.planner == nil {
		seqShare = 1.0
	}

	s.logger.Info().
		Int("workers", workers).
		Int("seeds", len(s.seeds)).
		Int("max_tests", s.limits.MaxTests).
		Int("duration_sec", s.limits.DurationSec).
		Float64("sequence_share", seqShare).
		Int("min_tests_per_endpoint", s.limits.MinTestsPerEndpoint).
		Msg("campaign running")

	// Build seed ID index for weighted selection (used in session mode).
	seedIDs := make([]string, len(s.seeds))
	seedIndices := make([]int, len(s.seeds))
	for i, session := range s.seeds {
		seedIDs[i] = session.ID
		seedIndices[i] = i
	}

	for {
		// Stop an exploration-only campaign when its bounded frontier has no work left.
		if s.explorationOnly && s.sequence != nil && s.sequence.Explorer != nil && s.sequence.Explorer.Finished() {
			s.logger.Info().Msg("state exploration frontier exhausted")
			return
		}
		if s.limits.MaxTests > 0 && testsGenerated >= s.limits.MaxTests {
			s.logger.Info().Msg("max_tests reached")
			return
		}

		select {
		case <-ctx.Done():
			return
		default:
		}

		// Decide between session-mode (whole-session replay/mutation) and
		// targeted single-exchange mode driven by the EndpointPlanner.
		seed := s.rng.Int63()
		var task SeedTask
		if seqShare > 0 && s.rng.Float64() < seqShare {
			sessionIndex := 0
			if len(s.seeds) > 1 {
				weights := s.feedback.NormalizedWeights(seedIDs)
				sessionIndex = weightedPick(seedIndices, weights, s.rng)
			}
			task = SeedTask{
				Session:      s.seeds[sessionIndex],
				sessionIndex: sessionIndex,
				MutationSeed: seed,
				SessionMode:  true,
			}
		} else {
			key, ref := s.planner.Pick()
			task = SeedTask{
				Session:        s.seeds[ref.SessionIdx],
				sessionIndex:   ref.SessionIdx,
				MutationSeed:   seed,
				TargetEndpoint: key,
				TargetExchange: ref.ExchangeIdx,
				SessionMode:    false,
			}
		}

		s.execution.taskGenerated()
		if !queue.Push(ctx, task) {
			return
		}
		testsGenerated++
	}
}

// weightedPick selects an item from items using a probability distribution.
// Weights must be normalized (sum to 1.0). Uses cumulative distribution sampling.
func weightedPick[T any](items []T, weights []float64, rng *rand.Rand) T {
	if len(weights) != len(items) || len(items) == 0 {
		var zero T
		return zero
	}
	r := rng.Float64()
	cumulative := 0.0
	for i, w := range weights {
		cumulative += w
		if r < cumulative {
			return items[i]
		}
	}
	// Fallback: return last item
	return items[len(items)-1]
}
