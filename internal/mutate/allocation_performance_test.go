package mutate

import (
	"encoding/base64"
	"fmt"
	"math/rand"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

// Measure owned mutation results separately from network, SQL and artifact I/O.
func BenchmarkMutationAllocations(b *testing.B) {
	for _, size := range []int{1024, 65536} {
		for _, primitive := range []bool{false, true} {
			b.Run(fmt.Sprintf("bytes=%d/primitive=%t", size, primitive), func(b *testing.B) {
				ex := model.Exchange{Request: model.RequestData{
					Method: "POST", Path: "/payload",
					Headers: map[string][]string{"Content-Type": {"application/octet-stream"}, "X-Probe": {"seed"}},
					BodyB64: base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", size))),
				}, Response: model.ResponseData{Headers: map[string][]string{"X-Seed": {"original"}}}}
				cfg := model.MutationConfig{Headers: !primitive, Header: []string{"add"}, PrimitiveBody: primitive, Primitive: []string{"bitflip"}, MaxBodyLen: 1 << 20}
				pipeline := NewPipeline(cfg, PipelineResources{})
				rng := rand.New(rand.NewSource(42))
				b.ReportAllocs()
				b.SetBytes(int64(size))
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					result := pipeline.Mutate(ex, rng, 1)
					if result.Status != MutationApplied || len(result.Changes) == 0 {
						b.Fatalf("mutation was not applied: %s %s", result.Status, result.Reason)
					}
				}
			})
		}
	}
}
