package model

import "testing"

// Every mutable layer of a cloned exchange belongs to the clone, including optional bounds.
func TestCloneExchangeOwnsScalarBoundsAndNestedData(t *testing.T) {
	min, max := float64(1), float64(10)
	short, long := uint64(2), uint64(12)
	original := Exchange{Request: RequestData{Headers: map[string][]string{"X-Request": {"old"}}, SchemaHints: []ParameterHint{{Minimum: &min, Maximum: &max, MinLength: &short, MaxLength: &long, Enum: []string{"old"}}}}, Response: ResponseData{Headers: map[string][]string{"X-Response": {"old"}}}, ReplayState: &ReplayState{Bindings: []ValueBinding{{ProducerStep: "old"}}, ExpectedSources: []ValueRef{{Key: "old"}}}}
	cloned := CloneExchange(original)
	a, b := original.Request.SchemaHints[0], cloned.Request.SchemaHints[0]
	if a.Minimum == b.Minimum || a.Maximum == b.Maximum || a.MinLength == b.MinLength || a.MaxLength == b.MaxLength {
		t.Fatal("scalar constraint alias")
	}
	*b.Minimum = 3
	*b.Maximum = 99
	*b.MinLength = 4
	*b.MaxLength = 77
	cloned.Request.SchemaHints[0].Enum[0] = "new"
	cloned.Request.Headers["X-Request"][0] = "new"
	cloned.Response.Headers["X-Response"][0] = "new"
	cloned.ReplayState.Bindings[0].ProducerStep = "new"
	cloned.ReplayState.ExpectedSources[0].Key = "new"
	if min != 1 || max != 10 || short != 2 || long != 12 || a.Enum[0] != "old" || original.Request.Headers["X-Request"][0] != "old" || original.Response.Headers["X-Response"][0] != "old" || original.ReplayState.Bindings[0].ProducerStep != "old" || original.ReplayState.ExpectedSources[0].Key != "old" {
		t.Fatal("clone modified its source", original)
	}
}
func TestCloneExchangePreservesNilFields(t *testing.T) {
	empty := CloneExchange(Exchange{})
	if empty.Request.Headers != nil || empty.Response.Headers != nil || empty.Request.SchemaHints != nil || empty.ReplayState != nil {
		t.Fatal("nil data became populated", empty)
	}
	empty = CloneExchange(Exchange{Request: RequestData{SchemaHints: []ParameterHint{{}}}})
	hint := empty.Request.SchemaHints[0]
	if hint.Minimum != nil || hint.Maximum != nil || hint.MinLength != nil || hint.MaxLength != nil || hint.Enum != nil {
		t.Fatal("nil hints became populated", hint)
	}
}
