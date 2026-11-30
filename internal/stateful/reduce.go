package stateful

import "ffuuzz/internal/model"

// ReduceSequence removes the same recorded step from both sides and rebuilds
// the recognized operator. Required producers and the semantic edge stay intact.
func ReduceSequence(control, candidate []model.Exchange, idx int, proof *model.SequenceCriterion, remove int) ([]model.Exchange, []model.Exchange, int, *model.SequenceCriterion, []int, error) {
	if _, err := ValidateSequencePair(control, candidate, idx, proof); err != nil {
		return nil, nil, 0, nil, nil, err
	}
	if remove <= 0 || remove >= len(control) || remove == proof.Producer || remove == proof.Consumer || remove == proof.ControlIndex {
		return nil, nil, 0, nil, nil, errData
	}
	// Stable step identifiers keep bindings valid; Edges rejects orphaned producers.
	reduced := make([]model.Exchange, 0, len(control)-1)
	for i, ex := range control {
		if i != remove {
			reduced = append(reduced, model.CloneExchange(ex))
		}
	}
	remap := func(i int) int {
		if i > remove {
			return i - 1
		}
		return i
	}
	p := *proof
	p.Producer, p.Consumer, p.ControlIndex = remap(p.Producer), remap(p.Consumer), remap(p.ControlIndex)
	p.Order = nil
	var kept []int
	newIdx := -1
	for i, n := range proof.Order {
		if n == remove {
			continue
		}
		if i == idx {
			newIdx = len(kept)
		}
		p.Order = append(p.Order, remap(n))
		kept = append(kept, i)
	}
	if newIdx < 0 {
		return nil, nil, 0, nil, nil, errData
	}
	// Recompute the abstract prefix identity after reindexing, never guess it.
	if proof.StateTransition != nil {
		transition := *proof.StateTransition
		transition.Action = remap(transition.Action)
		p.StateTransition = &transition
		m, err := compileStateModel(reduced)
		if err != nil {
			return nil, nil, 0, nil, nil, err
		}
		s := abstractState{last: -1}
		for _, action := range p.Order[:len(p.Order)-1] {
			if !m.ready(s, action) {
				return nil, nil, 0, nil, nil, errData
			}
			s = m.advance(s, action)
		}
		transition.From = s.id()
	}
	out, err := BuildSequence(reduced, p)
	if err != nil {
		return nil, nil, 0, nil, nil, err
	}
	if _, err = ValidateSequencePair(reduced, out, newIdx, &p); err != nil {
		return nil, nil, 0, nil, nil, err
	}
	return reduced, out, newIdx, &p, kept, nil
}
