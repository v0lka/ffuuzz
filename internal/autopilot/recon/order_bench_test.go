package recon

import (
	"fmt"
	"testing"

	"ffuuzz/internal/autopilot/contract"
)

// Include the full selected inventory and all dependency checks in one validation.
func BenchmarkReconDependencyValidation(b *testing.B) {
	for _, tc := range []struct {
		name         string
		operations   int
		sameScenario bool
	}{
		{"ordered", 64, true},
		{"different_scenarios", 64, false},
		{"disjoint_large_operations", 2, false},
	} {
		b.Run(tc.name, func(b *testing.B) {
			exchanges := map[string]Exchange{}
			recordings := map[string]Recording{}
			selected := map[string]bool{}
			for i := range contract.MaxReconExchanges {
				operation, recording := fmt.Sprint(i%tc.operations), "scenario"
				if !tc.sameScenario {
					recording = operation
				}
				id := fmt.Sprint(i)
				exchanges[id] = Exchange{ID: id, OperationID: operation, RecordingID: recording, Sequence: i}
				recordings[recording] = Recording{Kind: "scenario", Complete: true}
				selected[id] = true
			}
			dependencies := [][2]string{}
			for i := range tc.operations - 1 {
				dependencies = append(dependencies, [2]string{fmt.Sprint(i), fmt.Sprint(i + 1)})
			}
			for _, indexed := range []bool{false, true} {
				method := "scan"
				if indexed {
					method = "index"
				}
				b.Run(method, func(b *testing.B) {
					b.ReportAllocs()
					for b.Loop() {
						var order selectedOrder
						if indexed {
							order = indexSelectedOrder(exchanges, recordings, selected)
						}
						valid := true
						for _, dependency := range dependencies {
							var ordered bool
							if indexed {
								ordered = order.precedes(dependency[0], dependency[1])
							} else {
								ordered = scanDependency(dependency[0], dependency[1], exchanges, recordings, selected)
							}
							if !ordered {
								valid = false
								break // Host validation stops at its first unsupported edge.
							}
						}
						if valid != tc.sameScenario {
							b.Fatal("unexpected sequence evidence")
						}
					}
				})
			}
		})
	}
}
