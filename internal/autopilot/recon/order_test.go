package recon

import (
	"fmt"
	"math/rand"
	"testing"
)

func TestSelectedOrderRequiresSelectedCompleteScenarioEvidence(t *testing.T) {
	for _, tc := range []struct {
		name                                   string
		a, b                                   []int
		kind                                   string
		complete, selected, sameScenario, want bool
	}{
		{"ordered", []int{0}, []int{1}, "scenario", true, true, true, true},
		{"reversed", []int{2}, []int{1}, "scenario", true, true, true, false},
		{"equal", []int{1}, []int{1}, "scenario", true, true, true, false},
		{"interleaved", []int{8, 1}, []int{0, 3}, "scenario", true, true, true, true},
		{"different_scenarios", []int{0}, []int{1}, "scenario", true, true, false, false},
		{"unselected_child", []int{0}, []int{1}, "scenario", true, false, true, false},
		{"incomplete", []int{0}, []int{1}, "scenario", false, true, true, false},
		{"independent", []int{0}, []int{1}, "independent", true, true, true, false},
		{"unclassified", []int{0}, []int{1}, "unclassified", true, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exchanges, selected := map[string]Exchange{}, map[string]bool{}
			recordings := map[string]Recording{"first": {Kind: tc.kind, Complete: tc.complete}, "second": {Kind: tc.kind, Complete: tc.complete}}
			for i, positions := range [][]int{tc.a, tc.b} {
				for j, position := range positions {
					id, recording := fmt.Sprintf("%d/%d", i, j), "first"
					if i == 1 && !tc.sameScenario {
						recording = "second"
					}
					exchanges[id] = Exchange{ID: id, OperationID: fmt.Sprint(i), RecordingID: recording, Sequence: position}
					selected[id] = i == 0 || tc.selected
				}
			}
			if got := indexSelectedOrder(exchanges, recordings, selected).precedes("0", "1"); got != tc.want {
				t.Fatal("incorrect scenario order", got)
			}
		})
	}
}

// Preserve the original exhaustive rule as an independent equivalence oracle.
func scanDependency(parent, child string, exchanges map[string]Exchange, recordings map[string]Recording, selected map[string]bool) bool {
	for _, a := range exchanges {
		if a.OperationID != parent || !selected[a.ID] || recordings[a.RecordingID].Kind != "scenario" || !recordings[a.RecordingID].Complete {
			continue
		}
		for _, b := range exchanges {
			if b.OperationID == child && selected[b.ID] && a.RecordingID == b.RecordingID && a.Sequence < b.Sequence {
				return true
			}
		}
	}
	return false
}

func compareSelectedOrder(t testing.TB, raw []byte) {
	t.Helper()
	exchanges, selected := map[string]Exchange{}, map[string]bool{}
	recordings := map[string]Recording{
		"0": {Kind: "scenario", Complete: true}, "1": {Kind: "scenario", Complete: true},
		"2": {Kind: "scenario"}, "3": {Kind: "independent", Complete: true},
		"4": {Kind: "unclassified", Complete: true},
	}
	raw = raw[:min(len(raw), 256)]
	for i := 0; i+3 < len(raw); i += 4 {
		id := fmt.Sprint(i)
		exchanges[id] = Exchange{ID: id, OperationID: fmt.Sprint(raw[i] % 4), RecordingID: fmt.Sprint(raw[i+1] % 6), Sequence: int(raw[i+2] % 32)}
		selected[id] = raw[i+3]&1 != 0
	}
	order := indexSelectedOrder(exchanges, recordings, selected)
	for parent := range 4 {
		for child := range 4 {
			a, b := fmt.Sprint(parent), fmt.Sprint(child)
			if order.precedes(a, b) != scanDependency(a, b, exchanges, recordings, selected) {
				t.Fatalf("indexed order changed the original evidence rule: %s -> %s; %x", a, b, raw)
			}
		}
	}
}

func TestSelectedOrderMatchesExhaustiveEvidence(t *testing.T) {
	rng := rand.New(rand.NewSource(58))
	for range 500 {
		raw := make([]byte, rng.Intn(257))
		_, _ = rng.Read(raw)
		compareSelectedOrder(t, raw)
	}
}

func FuzzSelectedOrderMatchesExhaustiveEvidence(f *testing.F) {
	f.Add([]byte{})
	f.Add([]byte{0, 0, 8, 1, 0, 0, 1, 1, 1, 0, 3, 1, 1, 0, 0, 1})
	f.Fuzz(func(t *testing.T, raw []byte) { compareSelectedOrder(t, raw) })
}
