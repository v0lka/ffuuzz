package stateful

import (
	"context"
	"crypto/sha256"
	"fmt"

	"ffuuzz/internal/model"
)

// Prepare owns its result and derives links only from this recording's earlier responses.
// The result can be saved verbatim: live values are collected again on every replay.
func Prepare(ctx context.Context, entries []model.Exchange, namespace string) ([]model.Exchange, []model.Dependency, error) {
	if len(entries) > MaxSteps {
		return nil, nil, errData
	}
	prepared := make([]model.Exchange, len(entries))
	var deps []model.Dependency
	type producer struct {
		index int
		value value
	}
	known := make(map[string]producer)
	ambiguous := make(map[string]bool)
	for i, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		prepared[i] = model.CloneExchange(entry)
		if prepared[i].ReplayState == nil {
			prepared[i].ReplayState = &model.ReplayState{}
		}
		// A stable occurrence identity survives reordering and artifact serialization.
		h := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d", namespace, i)))
		prepared[i].ReplayState.Step = fmt.Sprintf("step-%x", h[:16])
		prepared[i].ReplayState.Bindings = nil
		for _, consumer := range requestValues(entry.Request) {
			p, ok := known[consumer.scalar.value]
			if !ok || ambiguous[consumer.scalar.value] || len(consumer.ref.Key) > 2048 || len(p.value.ref.Key) > 2048 || !compatible(p.value, consumer) {
				continue
			}
			if consumer.scalar.number && !p.value.scalar.number {
				continue
			}
			if len(deps) >= MaxBindings {
				return nil, nil, errData
			}
			binding := model.ValueBinding{ProducerStep: prepared[p.index].ReplayState.Step, Source: p.value.ref, Target: consumer.ref, RecordedValue: consumer.scalar.value}
			if consumer.ref.Location == "json" {
				binding.TargetType = "string"
				if consumer.scalar.number {
					binding.TargetType = "number"
				}
			}
			prepared[i].ReplayState.Bindings = append(prepared[i].ReplayState.Bindings, binding)
			deps = append(deps, model.Dependency{Producer: p.index, Consumer: i, Source: binding.Source, Target: binding.Target, RecordedValue: binding.RecordedValue, Confidence: 0.9})
		}
		// Equal values from multiple producers have insufficient provenance.
		for _, source := range responseValues(entry.Request.Method, entry.Response) {
			key := source.scalar.value
			if old, ok := known[key]; ok {
				// JSON and Location may describe the same resource in one response.
				if old.index == i && old.value.ref.Location == "json" && source.ref.Location == "location" {
					continue
				}
				ambiguous[key] = true
			} else {
				known[key] = producer{index: i, value: source}
			}
		}
	}
	return prepared, deps, nil
}

// A coincidentally equal limit/page/status is not evidence of an identifier use.
func compatible(source, consumer value) bool {
	if consumer.ref.Location == "path" {
		return true
	}
	_, sourceToken := identityName(source.scalar.name)
	if source.ref.Location == "header" {
		sourceToken = true
	}
	if consumer.ref.Location == "header" {
		return sourceToken
	}
	name := consumer.ref.Key
	if consumer.ref.Location == "json" {
		name = consumer.scalar.name
	}
	id, token := identityName(name)
	return (id || token) && token == sourceToken
}
