package mutate

import (
	"bytes"
	"math/rand"

	"ffuuzz/internal/model"
)

// interestingValues contains boundary values commonly used in fuzz testing.
var interestingValues = [][]byte{
	{0x00},
	{0x01},
	{0xFF},
	{0x7F},                   // 127
	{0x80},                   // 128
	{0x00, 0x00},             // 0 (16-bit)
	{0xFF, 0xFF},             // 65535
	{0x00, 0x01},             // 256
	{0x7F, 0xFF},             // 32767
	{0x80, 0x00},             // 32768
	{0xFF, 0xFF, 0xFF, 0xFF}, // max uint32
	{0x7F, 0xFF, 0xFF, 0xFF}, // max int32
	{0x80, 0x00, 0x00, 0x00}, // min int32 (abs)
	{0x00, 0x00, 0x00, 0x00}, // 0 (32-bit)
}

// PrimitiveMutator applies byte-level mutation primitives to exchange bodies.
type PrimitiveMutator struct {
	MaxURLLen  int
	MaxHdrLen  int
	EnabledOps []string
	MaxBodyLen int
}

func (m *PrimitiveMutator) Mutate(ex model.Exchange, rng *rand.Rand, intensity float64) MutationResult {
	ex = cloneExchange(ex)
	ops := resolveOps(m.EnabledOps, allPrimitiveOps)
	if r, stop := mutationGuard(ex, rng, intensity, ops, allPrimitiveOps); stop {
		return r
	}
	// Decode into owned scratch; immutable input and evidence retain their bytes.
	decoded, ok := borrowDecodedBody(ex, m.MaxBodyLen)
	if !ok {
		return mutationOutcome(ex, MutationSkipped, "invalid_truncated_or_oversized_body")
	}
	defer decoded.release()
	body := decoded.data
	if len(body) == 0 {
		return mutationOutcome(ex, MutationSkipped, "empty_body")
	}
	op := ops[rng.Intn(len(ops))]
	// These byte operators always change data, so edit the owned decode in place.
	mayBeUnchanged := op != "bitflip" && op != "byteflip" && op != "arith"
	mutated := body
	if mayBeUnchanged {
		// Other operators retain the original bytes for an exact no-op comparison.
		scratch := borrowMutationBuffer(len(body))
		defer scratch.release()
		mutated = append(scratch.data[:0], body...)
	}
	switch op {
	case "bitflip":
		mutated = BitFlip(mutated, rng.Intn(len(mutated)*8))
	case "byteflip":
		mutated = ByteFlip(mutated, rng.Intn(len(mutated)))
	case "arith":
		delta := rng.Intn(34) - 17
		if delta >= 0 {
			delta++
		}
		mutated = ArithmeticAdd(mutated, rng.Intn(len(mutated)), delta)
	case "interesting":
		mutated = InterestingReplace(mutated, rng)
	case "block_op":
		mutated = BlockOperation(mutated, rng)
	case "splice":
		source := model.Exchange{Request: model.RequestData{BodyB64: ex.Response.BodyB64, BodyTruncated: ex.Response.BodyTruncated}}
		other, ok := decodedBody(source, m.MaxBodyLen)
		if !ok || len(other) == 0 {
			return mutationOutcome(ex, MutationSkipped, "missing_or_oversized_splice_source")
		}
		mutated = Splice(mutated, other, rng)
	}
	if len(mutated) > bodyBudget(m.MaxBodyLen) {
		return mutationOutcome(ex, MutationSkipped, "body_budget_exceeded")
	}
	if mayBeUnchanged && bytes.Equal(body, mutated) {
		return mutationOutcome(ex, MutationNoOp, "unchanged_body")
	}
	out := cloneExchange(ex)
	out.Request.BodyB64 = encodeMutationBody(mutated)
	deleteHeader(out.Request.Headers, "Content-Length")
	return finishMutation(ex, out, "primitive", op, "raw", m.MaxURLLen, m.MaxHdrLen, m.MaxBodyLen)
}

// BitFlip inverts a single bit at the given bit position.
func BitFlip(data []byte, bitPos int) []byte {
	if len(data) == 0 {
		return data
	}
	bitPos = ((bitPos % (len(data) * 8)) + len(data)*8) % (len(data) * 8)
	byteIdx := bitPos / 8
	bitIdx := uint(bitPos % 8)
	data[byteIdx] ^= 1 << bitIdx
	return data
}

// ByteFlip inverts all bits in the byte at pos.
func ByteFlip(data []byte, pos int) []byte {
	if len(data) == 0 {
		return data
	}
	pos = ((pos % len(data)) + len(data)) % len(data)
	data[pos] ^= 0xFF
	return data
}

// ArithmeticAdd adds delta to the byte at pos (wrapping).
func ArithmeticAdd(data []byte, pos, delta int) []byte {
	if len(data) == 0 {
		return data
	}
	pos = ((pos % len(data)) + len(data)) % len(data)
	data[pos] = byte(int(data[pos]) + delta)
	return data
}

// InterestingReplace replaces bytes at a random position with an interesting value.
func InterestingReplace(data []byte, rng *rand.Rand) []byte {
	if rng == nil {
		return data
	}
	if len(data) == 0 {
		return data
	}
	val := interestingValues[rng.Intn(len(interestingValues))]
	pos := rng.Intn(len(data))
	for i := 0; i < len(val) && pos+i < len(data); i++ {
		data[pos+i] = val[i]
	}
	return data
}

// BlockOperation performs a random block operation: insert, delete, duplicate, or replace.
func BlockOperation(data []byte, rng *rand.Rand) []byte {
	if rng == nil {
		return data
	}
	if len(data) == 0 {
		return data
	}
	op := rng.Intn(4)
	switch op {
	case 0: // insert
		return BlockInsert(data, rng)
	case 1: // delete
		return BlockDelete(data, rng)
	case 2: // duplicate
		return BlockDuplicate(data, rng)
	case 3: // replace
		return BlockReplace(data, rng)
	}
	return data
}

// BlockInsert inserts a random block at a random position.
func BlockInsert(data []byte, rng *rand.Rand) []byte {
	if rng == nil {
		return data
	}
	maxBlockSize := min(32, len(data)/2+1)
	if maxBlockSize < 1 {
		maxBlockSize = 1
	}
	blockLen := rng.Intn(maxBlockSize) + 1
	block := make([]byte, blockLen)
	rng.Read(block)
	pos := rng.Intn(len(data) + 1)
	result := make([]byte, 0, len(data)+blockLen)
	result = append(result, data[:pos]...)
	result = append(result, block...)
	result = append(result, data[pos:]...)
	return result
}

// BlockDelete removes a random block from data.
func BlockDelete(data []byte, rng *rand.Rand) []byte {
	if rng == nil {
		return data
	}
	if len(data) <= 1 {
		return data
	}
	maxBlockSize := min(32, len(data)/2)
	if maxBlockSize < 1 {
		maxBlockSize = 1
	}
	blockLen := rng.Intn(maxBlockSize) + 1
	pos := rng.Intn(len(data) - blockLen + 1)
	result := make([]byte, 0, len(data)-blockLen)
	result = append(result, data[:pos]...)
	result = append(result, data[pos+blockLen:]...)
	return result
}

// BlockDuplicate duplicates a block at its current position.
func BlockDuplicate(data []byte, rng *rand.Rand) []byte {
	if rng == nil || len(data) == 0 {
		return data
	}
	maxBlockSize := min(32, len(data)/2+1)
	if maxBlockSize < 1 {
		maxBlockSize = 1
	}
	blockLen := rng.Intn(maxBlockSize) + 1
	pos := rng.Intn(len(data))
	end := min(pos+blockLen, len(data))
	block := data[pos:end]
	result := make([]byte, 0, len(data)+len(block))
	result = append(result, data[:end]...)
	result = append(result, block...)
	result = append(result, data[end:]...)
	return result
}

// BlockReplace replaces a block with random bytes.
func BlockReplace(data []byte, rng *rand.Rand) []byte {
	if rng == nil {
		return data
	}
	maxBlockSize := min(32, len(data))
	if maxBlockSize < 1 {
		return data
	}
	blockLen := rng.Intn(maxBlockSize) + 1
	pos := rng.Intn(len(data) - blockLen + 1)
	rng.Read(data[pos : pos+blockLen])
	return data
}

// Splice combines parts of two byte slices.
func Splice(a, b []byte, rng *rand.Rand) []byte {
	if rng == nil {
		return append([]byte(nil), a...)
	}
	if len(a) == 0 {
		return append([]byte(nil), b...)
	}
	if len(b) == 0 {
		return append([]byte(nil), a...)
	}
	splitA := rng.Intn(len(a))
	splitB := rng.Intn(len(b))
	result := make([]byte, 0, splitA+len(b)-splitB)
	result = append(result, a[:splitA]...)
	result = append(result, b[splitB:]...)
	return result
}
