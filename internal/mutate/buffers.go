package mutate

import (
	"encoding/base64"
	"sync"

	"ffuuzz/internal/model"
)

// Pool only temporary bytes; returned exchanges and mutation evidence keep ownership.
type mutationBuffer struct {
	data []byte
	pool *sync.Pool
}

// Power-of-two classes avoid retaining an unusually large payload for small probes.
// Two extra bytes cover base64's conservative decoded length before padding is read.
var mutationBuffers [11]sync.Pool

func borrowMutationBuffer(size int) *mutationBuffer {
	for class, capacity := 0, 1024; class < len(mutationBuffers); class, capacity = class+1, capacity*2 {
		if size > capacity+2 {
			continue
		}
		pool := &mutationBuffers[class]
		buffer, _ := pool.Get().(*mutationBuffer)
		if buffer == nil {
			buffer = &mutationBuffer{data: make([]byte, capacity+2), pool: pool}
		}
		buffer.data = buffer.data[:size]
		return buffer
	}
	// Large requests remain bounded by campaign limits and are never retained.
	return &mutationBuffer{data: make([]byte, size)}
}

func (b *mutationBuffer) release() {
	if b.pool == nil {
		return
	}
	// A block operator may have written beyond the original length within capacity.
	b.data = b.data[:cap(b.data)]
	clear(b.data)
	b.pool.Put(b)
}

// Borrowed bytes must be released after the last consumer; no slice may escape.
func borrowDecodedBody(ex model.Exchange, limit int) (*mutationBuffer, bool) {
	limit = bodyBudget(limit)
	encoded := ex.Request.BodyB64
	if ex.Request.BodyTruncated || len(encoded) > base64.StdEncoding.EncodedLen(limit) {
		return nil, false
	}
	buffer := borrowMutationBuffer(base64.StdEncoding.DecodedLen(len(encoded)))
	n, err := base64.StdEncoding.Decode(buffer.data, []byte(encoded))
	if err != nil || n > limit {
		buffer.release()
		return nil, false
	}
	buffer.data = buffer.data[:n]
	return buffer, true
}

// Validation reuses scratch storage instead of allocating a discarded body copy.
func validMutationBody(ex model.Exchange, limit int) bool {
	if ex.Request.BodyB64 == "" {
		return !ex.Request.BodyTruncated
	}
	buffer, ok := borrowDecodedBody(ex, limit)
	if ok {
		buffer.release()
	}
	return ok
}

// Copy into an immutable string before recycling encoded bytes.
func encodeMutationBody(body []byte) string {
	buffer := borrowMutationBuffer(base64.StdEncoding.EncodedLen(len(body)))
	defer buffer.release()
	base64.StdEncoding.Encode(buffer.data, body)
	return string(buffer.data)
}
