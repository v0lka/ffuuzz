package model

// ValueRef identifies one scalar in a request or response. JSON uses RFC 6901
// pointers; path uses a zero-based index in strings.Split(path, "/")
type ValueRef struct {
	Location string `json:"location"` // json, path, query, form, header, cookie, location
	Key      string `json:"key,omitempty"`
	Index    int    `json:"index,omitempty"`
	Prefix   string `json:"prefix,omitempty"` // e.g. "Bearer "
}

// Dependency is evidence from one recording, not a proof of a server contract.
type Dependency struct {
	Producer      int      `json:"producer"`
	Consumer      int      `json:"consumer"`
	Source        ValueRef `json:"source"`
	Target        ValueRef `json:"target"`
	RecordedValue string   `json:"recorded_value"`
	Confidence    float64  `json:"confidence"`
}

type ValueBinding struct {
	ProducerStep  string   `json:"producer_step"`
	Source        ValueRef `json:"source"`
	Target        ValueRef `json:"target"`
	RecordedValue string   `json:"recorded_value"`
	// TargetType preserves deliberate JSON type mutations, even with the same text.
	TargetType string `json:"target_type,omitempty"`
	// AllowMissing is reserved for an intentional missing/reordered setup probe.
	AllowMissing bool `json:"allow_missing,omitempty"`
}

// SequenceCriterion maps candidate occurrences to an unchanged recorded control.
type SequenceCriterion struct {
	Operator        string                    `json:"operator"`
	Producer        int                       `json:"producer"`
	Consumer        int                       `json:"consumer"`
	Order           []int                     `json:"order"`
	ControlIndex    int                       `json:"control_index"`
	StateTransition *StateTransitionCriterion `json:"state_transition,omitempty"`
}

// StateMachineLimits bounds the campaign's transient abstract graph and probe length.
type StateMachineLimits struct {
	MaxModels      int `json:"max_models,omitempty"`
	MaxStates      int `json:"max_states,omitempty"`
	MaxTransitions int `json:"max_transitions,omitempty"`
	MaxDepth       int `json:"max_depth,omitempty"`
}

// StateTransitionCriterion describes an abstract state, not server-side ground truth.
type StateTransitionCriterion struct {
	Version int    `json:"version"`
	From    string `json:"from"`
	Action  int    `json:"action"`
}

// StateExplorationStats distinguishes recorded knowledge from live observations.
type StateExplorationStats struct {
	Enabled             bool `json:"enabled"`
	Models              int  `json:"models"`
	UnsupportedModels   int  `json:"unsupported_models"`
	States              int  `json:"states"`
	Transitions         int  `json:"transitions"`
	RecordedTransitions int  `json:"recorded_transitions"`
	Scheduled           int  `json:"scheduled"`
	Observed            int  `json:"observed"`
	Successful          int  `json:"successful"`
	Incomplete          int  `json:"incomplete"`
	Abandoned           int  `json:"abandoned"`
	InFlight            int  `json:"in_flight"`
	LimitReached        bool `json:"limit_reached"`
	Exhausted           bool `json:"exhausted"`
}

// ReplayState travels with exchanges through sequence mutations and artifacts
// It is deliberately separate from HTTP data and never sent as a header
type ReplayState struct {
	Step     string         `json:"step"`
	Bindings []ValueBinding `json:"bindings,omitempty"`
	// SuppressCookies prevents a client cookie jar from undoing an auth mutation.
	SuppressCookies bool `json:"suppress_cookies,omitempty"`
	// StopRedirect retains Location and avoids visiting a redirect probe's destination.
	StopRedirect bool `json:"stop_redirect,omitempty"`
	// StopOnFailure protects a known exploration prefix from continuing after failure.
	StopOnFailure bool `json:"stop_on_failure,omitempty"`
	// ExpectedSources makes a successful exploration prefix validate its produced values.
	ExpectedSources []ValueRef `json:"expected_sources,omitempty"`
}

// CloneExchange owns mutable request/response fields, scalar bounds and replay metadata.
func CloneExchange(ex Exchange) Exchange {
	clone := func(h map[string][]string) map[string][]string {
		if h == nil {
			return nil
		}
		out := make(map[string][]string, len(h))
		for k, v := range h {
			out[k] = append([]string(nil), v...)
		}
		return out
	}
	ex.Request.Headers = clone(ex.Request.Headers)
	ex.Response.Headers = clone(ex.Response.Headers)
	if ex.Request.SchemaHints != nil {
		ex.Request.SchemaHints = append([]ParameterHint(nil), ex.Request.SchemaHints...)
		for i := range ex.Request.SchemaHints {
			hint := &ex.Request.SchemaHints[i]
			hint.Enum = append([]string(nil), hint.Enum...)
			// Optional scalar bounds must not point back into the seed or another mutation.
			if hint.Minimum != nil {
				value := *hint.Minimum
				hint.Minimum = &value
			}
			if hint.Maximum != nil {
				value := *hint.Maximum
				hint.Maximum = &value
			}
			if hint.MinLength != nil {
				value := *hint.MinLength
				hint.MinLength = &value
			}
			if hint.MaxLength != nil {
				value := *hint.MaxLength
				hint.MaxLength = &value
			}
		}
	}
	if ex.ReplayState != nil {
		s := *ex.ReplayState
		s.Bindings = append([]ValueBinding(nil), s.Bindings...)
		s.ExpectedSources = append([]ValueRef(nil), s.ExpectedSources...)
		ex.ReplayState = &s
	}
	return ex
}
