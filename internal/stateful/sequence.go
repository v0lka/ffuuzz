package stateful

import (
	"fmt"
	"net/http"
	"reflect"
	"strings"

	"ffuuzz/internal/model"
)

// Edges describes dependencies between unique recorded occurrences, never request IDs.
func Edges(entries []model.Exchange) ([]model.Dependency, error) {
	if len(entries) == 0 || len(entries) > MaxSteps {
		return nil, errData
	}
	if _, err := NewRuntime(entries); err != nil {
		return nil, err
	}
	steps := make(map[string]int)
	for i, ex := range entries {
		if ex.ReplayState == nil || ex.ReplayState.Step == "" {
			return nil, errData
		}
		if _, exists := steps[ex.ReplayState.Step]; exists {
			return nil, errData
		}
		steps[ex.ReplayState.Step] = i
	}
	var deps []model.Dependency
	for c, ex := range entries {
		for _, b := range ex.ReplayState.Bindings {
			p, ok := steps[b.ProducerStep]
			if !ok || p >= c || b.AllowMissing {
				return nil, errData
			}
			deps = append(deps, model.Dependency{Producer: p, Consumer: c, Source: b.Source, Target: b.Target})
		}
	}
	return deps, nil
}

// A deletion must depend on a created resource rather than merely a login token.
func ResourceEdge(entries []model.Exchange, d model.Dependency) bool {
	if d.Producer < 0 || d.Producer >= len(entries) || d.Consumer >= len(entries) || d.Consumer <= d.Producer {
		return false
	}
	method := entries[d.Producer].Request.Method
	if method != http.MethodPost && method != http.MethodPut || d.Target.Location == "header" {
		return false
	}
	if d.Source.Location == "location" {
		return true
	}
	parts := strings.Split(d.Source.Key, "/")
	name := strings.ReplaceAll(strings.ReplaceAll(parts[len(parts)-1], "~1", "/"), "~0", "~")
	id, token := identityName(name)
	return d.Source.Location == "json" && id && !token
}

// Precedence includes inferred links and recorded uses before a related DELETE.
func Precedence(entries []model.Exchange, deps []model.Dependency) [][2]int {
	seen := make(map[[2]int]bool)
	var edges [][2]int
	add := func(p, c int) {
		k := [2]int{p, c}
		if p != c && !seen[k] {
			seen[k] = true
			edges = append(edges, k)
		}
	}
	for _, d := range deps {
		add(d.Producer, d.Consumer)
		if entries[d.Consumer].Request.Method == http.MethodDelete && ResourceEdge(entries, d) {
			for _, other := range deps {
				if other.Producer == d.Producer && other.Source == d.Source && other.Consumer < d.Consumer {
					add(other.Consumer, d.Consumer)
				}
			}
		}
	}
	return edges
}

// BuildSequence is shared by generation and proof validation; requests stay unchanged.
func BuildSequence(control []model.Exchange, criterion model.SequenceCriterion) ([]model.Exchange, error) {
	deps, err := Edges(control)
	if err != nil {
		return nil, err
	}
	p, c := criterion.Producer, criterion.Consumer
	found, resource := false, false
	for _, d := range deps {
		if d.Producer == p && d.Consumer == c {
			found = true
			resource = resource || ResourceEdge(control, d)
		}
	}
	if criterion.Operator != "state_explore" && (!found || criterion.StateTransition != nil) {
		return nil, errData
	}
	order := make([]int, 0, len(control)+1)
	for i := range control {
		order = append(order, i)
	}
	switch criterion.Operator {
	case "state_explore":
		order, err = validateExplorationOrder(control, criterion)
		if err != nil {
			return nil, err
		}
	case "drop_setup":
		order = append(order[:p], order[p+1:]...)
	case "consumer_before_producer":
		order = append(order[:c], order[c+1:]...)
		order = append(order, 0)
		copy(order[p+1:], order[p:])
		order[p] = c
	case "cleanup_without_creation":
		if !resource || control[c].Request.Method != http.MethodDelete {
			return nil, errData
		}
		// Retain unrelated setup (including authentication), dropping resource descendants.
		removed := map[int]bool{p: true}
		for i := p + 1; i < c; i++ {
			for _, d := range deps {
				if d.Consumer == i && removed[d.Producer] {
					removed[i] = true
				}
			}
		}
		order = order[:0]
		for i := 0; i <= c; i++ {
			if !removed[i] {
				order = append(order, i)
			}
		}
	case "replay_cleanup":
		if !resource || control[c].Request.Method != http.MethodDelete {
			return nil, errData
		}
		order = append(order, 0)
		copy(order[c+2:], order[c+1:])
		order[c+1] = c
	case "dependency_preserving":
		if len(criterion.Order) != len(control) {
			return nil, errData
		}
		positions := make(map[int]int)
		for i, n := range criterion.Order {
			if n < 0 || n >= len(control) {
				return nil, errData
			}
			if _, exists := positions[n]; exists {
				return nil, errData
			}
			positions[n] = i
		}
		for _, edge := range Precedence(control, deps) {
			if positions[edge[0]] >= positions[edge[1]] {
				return nil, errData
			}
		}
		order = append([]int(nil), criterion.Order...)
	default:
		return nil, errData
	}
	if len(order) > MaxSteps || criterion.Order != nil && !reflect.DeepEqual(order, criterion.Order) {
		return nil, errData
	}
	result := make([]model.Exchange, len(order))
	available := make(map[string]bool)
	for i, n := range order {
		result[i] = model.CloneExchange(control[n])
		if criterion.Operator == "state_explore" {
			result[i].ReplayState.StopOnFailure = i < len(order)-1
			if result[i].ReplayState.StopOnFailure {
				seenSources := make(map[model.ValueRef]bool)
				for _, d := range deps {
					if d.Producer == n && !seenSources[d.Source] {
						result[i].ReplayState.ExpectedSources = append(result[i].ReplayState.ExpectedSources, d.Source)
						seenSources[d.Source] = true
					}
				}
			}
		}
		for j := range result[i].ReplayState.Bindings {
			b := &result[i].ReplayState.Bindings[j]
			b.AllowMissing = !available[b.ProducerStep]
		}
		available[result[i].ReplayState.Step] = true
	}
	if _, err := NewRuntime(result); err != nil {
		return nil, err
	}
	return result, nil
}

// ValidateSequencePair grants a different prefix only to an exact recognized mutation.
func ValidateSequencePair(control, candidate []model.Exchange, idx int, proof *model.SequenceCriterion) (int, error) {
	if proof == nil || idx < 0 || idx >= len(candidate) || len(proof.Order) != len(candidate) || proof.ControlIndex < 0 || proof.ControlIndex >= len(control) || proof.Order[idx] != proof.ControlIndex {
		return 0, errData
	}
	// Exploration changes one outgoing transition, so only its final action is evidence.
	if proof.Operator == "state_explore" && (idx != len(candidate)-1 || proof.ControlIndex != proof.Consumer) {
		return 0, errData
	}
	expected, err := BuildSequence(control, *proof)
	if err != nil {
		return 0, err
	}
	for i := range expected {
		a, b := expected[i], candidate[i]
		if a.RequestID != b.RequestID || !reflect.DeepEqual(a.Request, b.Request) || !reflect.DeepEqual(a.ReplayState, b.ReplayState) {
			return 0, fmt.Errorf("sequence proof changes an unrelated request or binding")
		}
	}
	// A later edit cannot explain a finding in an unchanged earlier prefix.
	if !SequenceTargetChanged(proof.Order, idx) {
		return 0, fmt.Errorf("sequence target has an unchanged preparation prefix")
	}
	return proof.ControlIndex, nil
}

// Credit a sequence operation only when a request with changed preparation is reached.
func SequenceTargetChanged(order []int, idx int) bool {
	if idx < 0 || idx >= len(order) {
		return false
	}
	if order[idx] != idx {
		return true
	}
	for i := 0; i <= idx; i++ {
		if order[i] != i {
			return true
		}
	}
	return false
}
