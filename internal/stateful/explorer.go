package stateful

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"sort"
	"sync"

	"ffuuzz/internal/model"
)

type transitionKey struct {
	from   abstractState
	action int
}
type exploredEdge struct {
	attempts int
	ticket   uint64
	done     bool
}
type exploredNode struct {
	state abstractState
	path  []int
}
type exploredGraph struct {
	model   *stateModel
	nodes   []*exploredNode
	byState map[abstractState]*exploredNode
	edges   map[transitionKey]*exploredEdge
}

// Explorer owns only bounded abstract metadata; it never retains HTTP bodies or credentials.
type Explorer struct {
	mu         sync.Mutex
	limits     model.StateMachineLimits
	expected   int
	graphs     map[[32]byte]*exploredGraph
	stats      model.StateExplorationStats
	nextTicket uint64
}

func NewExplorer(limits model.StateMachineLimits, expectedModels int) (*Explorer, error) {
	l, err := ResolveExplorationLimits(limits)
	if err != nil {
		return nil, err
	}
	if expectedModels <= 0 {
		expectedModels = 1
	}
	limited := expectedModels > l.MaxModels
	if limited {
		expectedModels = l.MaxModels
	}
	return &Explorer{limits: l, expected: expectedModels, graphs: make(map[[32]byte]*exploredGraph), stats: model.StateExplorationStats{Enabled: true, LimitReached: limited}}, nil
}

// Probe is a one-use reservation. Closing an unfinished probe permits one bounded retry.
type Probe struct {
	Criterion *model.SequenceCriterion
	owner     *Explorer
	graph     *exploredGraph
	key       transitionKey
	ticket    uint64
	order     []int
}

// Observation contains no response bytes; failed prefixes cannot expand the graph.
type Observation struct {
	Step     string
	Complete bool
	Produced bool
	Status   int
}

func (p *Probe) Close() {
	if p != nil {
		p.Observe(nil)
	}
}

// The fingerprint includes request/binding identity but excludes recorded response bodies.
func explorationKey(entries []model.Exchange) [32]byte {
	h := sha256.New()
	e := json.NewEncoder(h)
	for _, ex := range entries {
		_ = e.Encode(struct {
			Request   model.RequestData
			State     *model.ReplayState
			Status    int
			Truncated bool
		}{ex.Request, ex.ReplayState, ex.Response.Status, ex.Response.BodyTruncated})
	}
	var key [32]byte
	copy(key[:], h.Sum(nil))
	return key
}

// Seed only transitions observed in the original successful recording.
func initialGraph(m *stateModel) *exploredGraph {
	g := &exploredGraph{model: m, byState: make(map[abstractState]*exploredNode), edges: make(map[transitionKey]*exploredEdge)}
	s := abstractState{last: -1}
	n := &exploredNode{state: s}
	g.nodes = append(g.nodes, n)
	g.byState[s] = n
	var path []int
	for action := range m.steps {
		g.edges[transitionKey{s, action}] = &exploredEdge{done: true}
		s = m.advance(s, action)
		path = append(path, action)
		if g.byState[s] == nil {
			n = &exploredNode{state: s, path: append([]int(nil), path...)}
			g.nodes = append(g.nodes, n)
			g.byState[s] = n
		}
	}
	return g
}

// Scan shortest known successful prefixes first; no random permutations are queued.
func (e *Explorer) frontier(g *exploredGraph, maxDepth int) (*exploredNode, int, *exploredEdge) {
	nodes := append([]*exploredNode(nil), g.nodes...)
	sort.SliceStable(nodes, func(i, j int) bool { return len(nodes[i].path) < len(nodes[j].path) })
	for _, node := range nodes {
		if len(node.path)+1 > maxDepth {
			// Depth exhaustion is a bounded cutoff, not complete application coverage.
			for action := range g.model.steps {
				if g.model.ready(node.state, action) && g.edges[transitionKey{node.state, action}] == nil {
					e.stats.LimitReached = true
					break
				}
			}
			continue
		}
		for action := range g.model.steps {
			if !g.model.ready(node.state, action) {
				continue
			}
			edge := g.edges[transitionKey{node.state, action}]
			if edge != nil && (edge.done || edge.ticket != 0 || edge.attempts >= 2) {
				continue
			}
			if edge == nil && e.stats.Transitions >= e.limits.MaxTransitions {
				continue
			}
			return node, action, edge
		}
	}
	return nil, 0, nil
}

// Next leases one unexplored state/action pair, shared by all campaign workers.
func (e *Explorer) Next(ctx context.Context, entries []model.Exchange, maxDepth int) (*Probe, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "cancelled", err
	}
	if len(entries) == 0 || len(entries) > MaxSteps {
		return nil, "unsupported_recording", nil
	}
	key := explorationKey(entries)
	e.mu.Lock()
	defer e.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, "cancelled", err
	}
	g, known := e.graphs[key]
	if !known {
		// Admit an entire recorded model only when both global graph budgets can hold it.
		if len(e.graphs) >= e.limits.MaxModels {
			e.stats.LimitReached = true
			return nil, "model_limit", nil
		}
		m, err := compileStateModel(entries)
		if err != nil {
			e.graphs[key] = nil
			e.stats.UnsupportedModels++
			return nil, "unsupported_recording", nil
		}
		g = initialGraph(m)
		if e.stats.States+len(g.nodes) > e.limits.MaxStates || e.stats.Transitions+len(g.edges) > e.limits.MaxTransitions {
			e.graphs[key] = nil
			e.stats.UnsupportedModels++
			e.stats.LimitReached = true
			return nil, "graph_limit", nil
		}
		e.graphs[key] = g
		e.stats.Models++
		e.stats.States += len(g.nodes)
		e.stats.Transitions += len(g.edges)
		e.stats.RecordedTransitions += len(g.edges)
	}
	if g == nil {
		return nil, "unsupported_recording", nil
	}
	if maxDepth <= 0 || maxDepth > e.limits.MaxDepth {
		maxDepth = e.limits.MaxDepth
	}
	node, action, edge := e.frontier(g, maxDepth)
	if node == nil {
		if e.stats.Transitions >= e.limits.MaxTransitions {
			e.stats.LimitReached = true
		}
		return nil, "frontier_exhausted_or_busy", nil
	}
	k := transitionKey{node.state, action}
	// A ticket prevents duplicate work and makes completion callbacks idempotent.
	if edge == nil {
		edge = &exploredEdge{}
		g.edges[k] = edge
		e.stats.Transitions++
	}
	e.nextTicket++
	edge.ticket = e.nextTicket
	edge.attempts++
	e.stats.Scheduled++
	e.stats.InFlight++
	order := append(append([]int(nil), node.path...), action)
	c := &model.SequenceCriterion{Operator: "state_explore", Producer: -1, Consumer: action, ControlIndex: action, Order: append([]int(nil), order...), StateTransition: &model.StateTransitionCriterion{Version: 1, From: node.state.id(), Action: action}}
	return &Probe{Criterion: c, owner: e, graph: g, key: k, ticket: edge.ticket, order: order}, "", nil
}

// Complete responses cover the final probe; only successful responses add reachable states.
func (p *Probe) Observe(samples []Observation) {
	e := p.owner
	e.mu.Lock()
	defer e.mu.Unlock()
	edge := p.graph.edges[p.key]
	if edge.ticket != p.ticket {
		return
	}
	edge.ticket = 0
	e.stats.InFlight--
	valid := len(samples) == len(p.order)
	// Prefix responses must establish every state assumption used by the final action.
	for i, s := range samples {
		if i >= len(p.order) || s.Step != p.graph.model.steps[p.order[i]] || !s.Complete || s.Status < 100 || s.Status > 599 || i < len(p.order)-1 && (s.Status < 200 || s.Status >= 300 || p.graph.model.produces[p.order[i]] != 0 && !s.Produced) {
			valid = false
			break
		}
	}
	if !valid {
		e.stats.Incomplete++
		if edge.attempts >= 2 {
			edge.done = true
			e.stats.Abandoned++
		}
		return
	}
	edge.done = true
	e.stats.Observed++
	status := samples[len(samples)-1].Status
	if status < 200 || status >= 300 {
		return
	}
	if p.graph.model.produces[p.key.action] != 0 && !samples[len(samples)-1].Produced {
		return
	}
	e.stats.Successful++
	// Only an observed successful action can make a new abstract state reachable.
	s := p.graph.model.advance(p.key.from, p.key.action)
	if existing := p.graph.byState[s]; existing != nil {
		if len(p.order) < len(existing.path) {
			existing.path = append([]int(nil), p.order...)
		}
		return
	}
	if e.stats.States >= e.limits.MaxStates {
		e.stats.LimitReached = true
		return
	}
	n := &exploredNode{state: s, path: append([]int(nil), p.order...)}
	p.graph.nodes = append(p.graph.nodes, n)
	p.graph.byState[s] = n
	e.stats.States++
}

func (e *Explorer) finished() bool {
	if e.stats.InFlight != 0 {
		return false
	}
	if len(e.graphs) < e.expected && e.stats.States < e.limits.MaxStates && e.stats.Transitions < e.limits.MaxTransitions {
		return false
	}
	for _, g := range e.graphs {
		if g != nil {
			if node, _, _ := e.frontier(g, e.limits.MaxDepth); node != nil {
				return false
			}
		}
	}
	return true
}

// Statistics remain useful after graph disposal; no inferred IDs are exposed.
func (e *Explorer) Stats() model.StateExplorationStats {
	e.mu.Lock()
	defer e.mu.Unlock()
	finished := e.finished()
	s := e.stats
	s.Exhausted = finished
	return s
}

func (e *Explorer) Finished() bool { return e.Stats().Exhausted }
