package mutate

import (
	"context"
	"encoding/json"
	"math"
	"math/rand"
	"reflect"
	"strconv"

	"ffuuzz/internal/model"
	"ffuuzz/internal/stateful"
)

// AllSeqOps remains the legacy default; semantic operations require inferred dependencies.
var AllSeqOps = []string{"drop", "duplicate", "swap", "perstep"}

var SemanticSeqOps = []string{"drop_setup", "consumer_before_producer", "cleanup_without_creation", "replay_cleanup", "dependency_preserving"}

// SequenceOperators exposes the complete catalog without changing legacy defaults.
func SequenceOperators() []string {
	ops := append(append([]string(nil), AllSeqOps...), SemanticSeqOps...)
	return append(ops, "state_explore")
}

type SeqMutator struct {
	EnabledOps          []string
	MaxExchanges        int
	StepMutator         ExchangeMutator
	DependencyInference bool
	Explorer            *stateful.Explorer
}

func (m *SeqMutator) Mutate(exs []model.Exchange, rng *rand.Rand, intensity float64) SequenceMutationResult {
	return m.MutateContext(context.Background(), exs, rng, intensity)
}

// Context cancellation also interrupts model construction before any traffic is scheduled.
func (m *SeqMutator) MutateContext(ctx context.Context, exs []model.Exchange, rng *rand.Rand, intensity float64) SequenceMutationResult {
	result := copyExchanges(exs)
	outcome := func(status MutationStatus, reason string) SequenceMutationResult {
		return SequenceMutationResult{Exchanges: copyExchanges(exs), Status: status, Reason: reason}
	}
	ops := resolveOps(m.EnabledOps, AllSeqOps)
	if m.EnabledOps == nil {
		ops = defaultOperators("seq", operatorFeatures{sequence: true, inference: m.DependencyInference, exploration: m.Explorer != nil})
	}
	if ctx.Err() != nil {
		return outcome(MutationSkipped, "cancelled")
	}
	if rng == nil || intensity <= 0 || math.IsNaN(intensity) || len(ops) == 0 {
		return outcome(MutationSkipped, "disabled_or_missing_rng")
	}
	for _, op := range ops {
		valid := false
		for _, k := range SequenceOperators() {
			if op == k {
				valid = true
				break
			}
		}
		if !valid {
			return outcome(MutationGenerationError, "unknown_operator:"+op)
		}
	}
	limit := m.MaxExchanges
	if limit <= 0 {
		limit = 1024
	}
	op := ops[rng.Intn(len(ops))]
	if len(exs) > limit && op != "state_explore" {
		return outcome(MutationSkipped, "sequence_budget_exceeded")
	}
	if len(exs) == 0 {
		return outcome(MutationSkipped, "empty_sequence")
	}
	if op == "state_explore" {
		r := m.mutateExploration(ctx, exs, limit)
		r.ExplorationSelected = true
		return r
	}
	for _, semantic := range SemanticSeqOps {
		if op == semantic {
			if !m.DependencyInference {
				return outcome(MutationSkipped, "dependency_inference_required")
			}
			return m.mutateSemantic(exs, op, rng, limit)
		}
	}
	indices := make([]int, len(exs))
	for i := range indices {
		indices[i] = i
	}
	var changes []MutationChange
	switch op {
	case "drop":
		if len(result) < 2 {
			return outcome(MutationSkipped, "sequence_too_short")
		}
		i := 1 + rng.Intn(len(result)-1)
		result = append(result[:i], result[i+1:]...)
		indices = append(indices[:i], indices[i+1:]...)
	case "duplicate":
		if len(result) >= limit {
			return outcome(MutationSkipped, "sequence_budget_exceeded")
		}
		i := rng.Intn(len(result))
		result = append(result[:i+1], append([]model.Exchange{cloneExchange(exs[i])}, result[i+1:]...)...)
		indices = append(indices[:i+1], append([]int{i}, indices[i+1:]...)...)
	case "swap":
		if len(result) < 2 {
			return outcome(MutationSkipped, "sequence_too_short")
		}
		i := rng.Intn(len(result) - 1)
		result[i], result[i+1] = result[i+1], result[i]
		indices[i], indices[i+1] = indices[i+1], indices[i]
	case "perstep":
		if m.StepMutator == nil {
			return outcome(MutationSkipped, "perstep_mutator_not_configured")
		}
		i := rng.Intn(len(result))
		r := m.StepMutator.Mutate(result[i], rng, intensity)
		if r.Status != MutationApplied || len(r.Operators) == 0 {
			status := r.Status
			if status == "" {
				status = MutationNoOp
			}
			return outcome(status, "perstep:"+r.Reason)
		}
		result[i] = r.Exchange
		changes = r.Changes
		for j := range changes {
			changes[j].Locator = "/sequence/" + strconv.Itoa(i) + changes[j].Locator
		}
		op += "(" + r.Operators[0] + ")"
	}
	if reflect.DeepEqual(exs, result) {
		return outcome(MutationNoOp, "unchanged_sequence")
	}
	if len(changes) == 0 {
		old := make([]int, len(exs))
		for i := range old {
			old[i] = i
		}
		a, _ := json.Marshal(old)
		b, _ := json.Marshal(indices)
		changes = []MutationChange{{Category: "seq", Operator: op, Family: "seq_" + op, Locator: "/sequence/order", OldValue: string(a), NewValue: string(b), Mode: "semantic", ExpectedRules: []model.FindingType{model.FindingStatusCodeChange, model.FindingResponseDiff}}}
	}
	return SequenceMutationResult{Exchanges: result, Operators: []string{"seq:" + op}, Status: MutationApplied, Changes: changes}
}

// A campaign-scoped explorer reserves one frontier edge; the worker must close the probe.
func (m *SeqMutator) mutateExploration(ctx context.Context, exs []model.Exchange, limit int) SequenceMutationResult {
	fail := func(reason string) SequenceMutationResult {
		return SequenceMutationResult{Exchanges: copyExchanges(exs), Status: MutationSkipped, Reason: reason}
	}
	if !m.DependencyInference || m.Explorer == nil {
		return fail("state_explorer_required")
	}
	probe, reason, err := m.Explorer.Next(ctx, exs, limit)
	if err != nil || probe == nil {
		return fail(reason)
	}
	result, err := stateful.BuildSequence(exs, *probe.Criterion)
	if err != nil || len(result) > limit {
		probe.Close()
		return fail("sequence_or_binding_budget_exceeded")
	}
	old := make([]int, len(exs))
	for i := range old {
		old[i] = i
	}
	a, _ := json.Marshal(old)
	b, _ := json.Marshal(probe.Criterion.Order)
	change := model.MutationChange{Category: "seq", Operator: "state_explore", Family: "seq_state_explore", Locator: "/sequence/order", OldValue: string(a), NewValue: string(b), Mode: "semantic", ExpectedRules: []model.FindingType{model.FindingServerError, model.FindingTimeout, model.FindingStatusCodeChange, model.FindingResponseDiff}}
	return SequenceMutationResult{Exchanges: result, Sequence: probe.Criterion, Exploration: probe, Operators: []string{"seq:state_explore"}, Status: MutationApplied, Changes: []MutationChange{change}}
}

// Semantic operations change only ordering; the worker must retain their request bytes.
func (m *SeqMutator) mutateSemantic(exs []model.Exchange, op string, rng *rand.Rand, limit int) SequenceMutationResult {
	fail := func(status MutationStatus, reason string) SequenceMutationResult {
		return SequenceMutationResult{Exchanges: copyExchanges(exs), Status: status, Reason: reason}
	}
	deps, err := stateful.Edges(exs)
	if err != nil {
		return fail(MutationGenerationError, "invalid_recorded_dependencies")
	}
	var choices []model.Dependency
	for _, d := range deps {
		if op == "cleanup_without_creation" || op == "replay_cleanup" {
			if exs[d.Consumer].Request.Method != "DELETE" || !stateful.ResourceEdge(exs, d) {
				continue
			}
		}
		choices = append(choices, d)
	}
	if len(choices) == 0 {
		return fail(MutationSkipped, "no_matching_dependency")
	}
	d := choices[rng.Intn(len(choices))]
	plan := &model.SequenceCriterion{Operator: op, Producer: d.Producer, Consumer: d.Consumer, ControlIndex: -1}
	if op == "dependency_preserving" {
		plan.Order = topologicalOrder(exs, deps, rng)
	}
	result, err := stateful.BuildSequence(exs, *plan)
	if err != nil || len(result) > limit {
		return fail(MutationSkipped, "sequence_or_binding_budget_exceeded")
	}
	indices := make(map[string]int)
	for i, ex := range exs {
		indices[ex.ReplayState.Step] = i
	}
	plan.Order = make([]int, len(result))
	old := make([]int, len(exs))
	for i := range old {
		old[i] = i
	}
	for i, ex := range result {
		plan.Order[i] = indices[ex.ReplayState.Step]
	}
	if reflect.DeepEqual(old, plan.Order) {
		return fail(MutationNoOp, "unchanged_sequence")
	}
	a, _ := json.Marshal(old)
	b, _ := json.Marshal(plan.Order)
	change := model.MutationChange{Category: "seq", Operator: op, Family: "seq_" + op, Locator: "/sequence/order", OldValue: string(a), NewValue: string(b), Mode: "semantic", ExpectedRules: []model.FindingType{model.FindingServerError, model.FindingTimeout, model.FindingStatusCodeChange, model.FindingResponseDiff}}
	return SequenceMutationResult{Exchanges: result, Operators: []string{"seq:" + op}, Status: MutationApplied, Changes: []MutationChange{change}, Sequence: plan}
}

// Randomized Kahn ordering respects both bindings and recorded resource cleanup edges.
func topologicalOrder(exs []model.Exchange, deps []model.Dependency, rng *rand.Rand) []int {
	degree := make([]int, len(exs))
	edges := make([][]int, len(exs))
	for _, edge := range stateful.Precedence(exs, deps) {
		degree[edge[1]]++
		edges[edge[0]] = append(edges[edge[0]], edge[1])
	}
	var ready, result []int
	for i, n := range degree {
		if n == 0 {
			ready = append(ready, i)
		}
	}
	for len(ready) > 0 {
		i := rng.Intn(len(ready))
		n := ready[i]
		ready = append(ready[:i], ready[i+1:]...)
		result = append(result, n)
		for _, next := range edges[n] {
			degree[next]--
			if degree[next] == 0 {
				ready = append(ready, next)
			}
		}
	}
	return result
}

func copyExchanges(exs []model.Exchange) []model.Exchange {
	if exs == nil {
		return nil
	}
	result := make([]model.Exchange, len(exs))
	for i, ex := range exs {
		result[i] = cloneExchange(ex)
	}
	return result
}
