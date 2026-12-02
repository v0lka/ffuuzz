package stateful

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/http"

	"ffuuzz/internal/model"
)

const MaxExploreActions = 32
const MaxExploreDepth = 32

// Defaults and hard ceilings apply across the campaign, not once per worker.
func ResolveExplorationLimits(l model.StateMachineLimits) (model.StateMachineLimits, error) {
	fields := []struct {
		value    *int
		def, max int
	}{
		{&l.MaxModels, 8, 32}, {&l.MaxStates, 64, 256},
		{&l.MaxTransitions, 256, 1024}, {&l.MaxDepth, 8, MaxExploreDepth},
	}
	for _, f := range fields {
		if *f.value < 0 || *f.value > f.max {
			return l, fmt.Errorf("state-machine limits exceed supported bounds")
		}
		if *f.value == 0 {
			*f.value = f.def
		}
	}
	return l, nil
}

// Values remain available after DELETE; the separate deleted mask tracks resource life.
type abstractState struct {
	have, deleted uint64
	last          int
}

func (s abstractState) id() string {
	var data [24]byte
	binary.LittleEndian.PutUint64(data[:8], s.have)
	binary.LittleEndian.PutUint64(data[8:16], s.deleted)
	binary.LittleEndian.PutUint64(data[16:], uint64(s.last+1))
	h := sha256.Sum256(data[:])
	return hex.EncodeToString(h[:16])
}

type stateModel struct {
	steps                       []string
	requires, produces, deletes []uint64
}

// This model accepts only bounded successful recordings; unknown error effects are excluded.
func compileStateModel(entries []model.Exchange) (*stateModel, error) {
	if len(entries) == 0 || len(entries) > MaxExploreActions {
		return nil, errData
	}
	deps, err := Edges(entries)
	if err != nil {
		return nil, err
	}
	m := &stateModel{steps: make([]string, len(entries)), requires: make([]uint64, len(entries)), produces: make([]uint64, len(entries)), deletes: make([]uint64, len(entries))}
	for i, ex := range entries {
		if ex.Response.Status < 200 || ex.Response.Status >= 300 || ex.Response.BodyTruncated || ex.Request.BodyTruncated || ex.ReplayState.StopOnFailure || len(ex.ReplayState.ExpectedSources) > 0 {
			return nil, errData
		}
		m.steps[i] = ex.ReplayState.Step
	}
	for _, d := range deps {
		bit := uint64(1) << d.Producer
		m.requires[d.Consumer] |= bit
		m.produces[d.Producer] |= bit
		if entries[d.Consumer].Request.Method == http.MethodDelete && ResourceEdge(entries, d) {
			m.deletes[d.Consumer] |= bit
		}
	}
	return m, nil
}

func (m *stateModel) ready(s abstractState, action int) bool {
	return action >= 0 && action < len(m.steps) && s.have&m.requires[action] == m.requires[action]
}

// Abstract effects are learned from recorded links, never from raw IDs or response text.
func (m *stateModel) advance(s abstractState, action int) abstractState {
	s.have |= m.produces[action]
	s.deleted = s.deleted&^m.produces[action] | m.deletes[action]
	s.last = action
	return s
}

// Saved exploration proofs need no live explorer and cannot authorize arbitrary wire edits.
func validateExplorationOrder(entries []model.Exchange, c model.SequenceCriterion) ([]int, error) {
	m, err := compileStateModel(entries)
	if err != nil {
		return nil, err
	}
	if c.StateTransition == nil || c.StateTransition.Version != 1 || len(c.Order) == 0 || len(c.Order) > MaxExploreDepth || c.Producer != -1 || c.Consumer != c.Order[len(c.Order)-1] || c.StateTransition.Action != c.Consumer {
		return nil, errData
	}
	s := abstractState{last: -1}
	for i, action := range c.Order {
		if !m.ready(s, action) {
			return nil, errData
		}
		if i == len(c.Order)-1 && s.id() != c.StateTransition.From {
			return nil, errData
		}
		s = m.advance(s, action)
	}
	return append([]int(nil), c.Order...), nil
}
