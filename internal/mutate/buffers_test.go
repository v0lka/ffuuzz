package mutate

import (
	"bytes"
	"encoding/base64"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"

	"ffuuzz/internal/model"
)

// Standard base64 acceptance, including CR/LF and padding, must remain unchanged.
func FuzzMutationBodyValidation(f *testing.F) {
	for _, encoded := range []string{"", "AA==", "AB==", "AAA=", "AAAA", "AA==\r\n", "A\nA==", "AAA", "AAAA$", "AA==AAAA", "AA==\n$"} {
		f.Add(encoded, uint16(4), false)
	}
	f.Fuzz(func(t *testing.T, encoded string, budget uint16, truncated bool) {
		if len(encoded) > 8192 {
			return
		}
		limit := int(budget%4096) + 1
		ex := model.Exchange{Request: model.RequestData{BodyB64: encoded, BodyTruncated: truncated}}
		_, want := decodedBody(ex, limit)
		if got := validMutationBody(ex, limit); got != want {
			t.Fatalf("base64 validation changed: got %t, want %t", got, want)
		}
	})
}

// Recycling and garbage collection must never change previously returned evidence.
func TestMutationResultsSurviveBufferReuse(t *testing.T) {
	for _, size := range []int{1, 1024, 65536, (1 << 20) + 1} {
		body := strings.Repeat("s", size)
		ex := protocolExchange("application/octet-stream", body)
		original := cloneExchange(ex)
		p := NewPipeline(model.MutationConfig{PrimitiveBody: true, Primitive: []string{"bitflip"}, MaxBodyLen: 2 << 20}, PipelineResources{})
		first := p.Mutate(ex, newRNG(42), 1)
		if first.Status != MutationApplied {
			t.Fatal("fixture mutation failed")
		}
		want := first
		want.Exchange = cloneExchange(first.Exchange)
		want.Changes = model.CloneMutationChanges(first.Changes)
		want.Operators = append([]string(nil), first.Operators...)

		// Contending workers exercise concurrent borrows and pool eviction.
		var wg sync.WaitGroup
		for worker := 0; worker < 4; worker++ {
			wg.Go(func() {
				for i := 0; i < 8; i++ {
					result := p.Mutate(ex, newRNG(int64(i+worker*8)), 1)
					if result.Status != MutationApplied {
						t.Error("concurrent mutation failed")
					}
				}
			})
		}
		wg.Wait()
		runtime.GC()
		if !reflect.DeepEqual(first, want) || !reflect.DeepEqual(ex, original) {
			t.Fatal("recycling changed retained evidence or the shared seed")
		}
		first.Exchange.Request.Headers["X-Unrelated"][0] = "changed"
		if !reflect.DeepEqual(ex, original) {
			t.Fatal("mutation output aliases seed metadata")
		}
	}
}

// Neither successful nor partially failed decodes may retain private bytes in a pool.
func TestMutationBufferReleaseClearsCapacity(t *testing.T) {
	buffer := borrowMutationBuffer(1100)
	retained := buffer.data[:cap(buffer.data)]
	copy(retained, bytes.Repeat([]byte("private-data"), len(retained)/12+1))
	buffer.release()
	if !bytes.Equal(retained, make([]byte, len(retained))) {
		t.Fatal("recycled capacity retains prior payload bytes")
	}
}

// Mutating an inapplicable payload and an invalid wire body must leave no stale result.
func TestPooledMutationsPreserveSkippedAndNoOpInputs(t *testing.T) {
	m := &PrimitiveMutator{MaxBodyLen: 1024, EnabledOps: []string{"bitflip"}}
	for _, body := range []string{"", "not-base64!"} {
		ex := protocolExchange("application/octet-stream", "seed")
		ex.Request.BodyB64 = body
		want := cloneExchange(ex)
		got := m.Mutate(ex, newRNG(42), 1)
		if got.Status == MutationApplied || len(got.Changes) != 0 || !reflect.DeepEqual(got.Exchange, want) {
			t.Fatal("skipped mutation leaked a previous result")
		}
	}
	// An unchanged interesting byte must still be recognized as a no-op.
	ex := protocolExchange("application/octet-stream", "\x00")
	m.EnabledOps = []string{"interesting"}
	for i := int64(0); i < 100; i++ {
		got := m.Mutate(ex, newRNG(i), 1)
		if got.Exchange.Request.BodyB64 == base64.StdEncoding.EncodeToString([]byte{0}) && got.Status != MutationNoOp {
			t.Fatal("unchanged byte was reported as an applied mutation")
		}
	}
}
