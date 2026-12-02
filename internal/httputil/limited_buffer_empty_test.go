package httputil

import "testing"

func TestFullLimitedBufferEmptyWriteIsNotTruncation(t *testing.T) {
	buffer := NewLimitedBuffer(3)
	_, _ = buffer.Write([]byte("abc"))
	for _, empty := range [][]byte{nil, {}} {
		if n, err := buffer.Write(empty); n != 0 || err != nil || buffer.Truncated() {
			t.Fatal("empty write discarded no bytes", n, err, buffer.Truncated())
		}
	}
	_, _ = buffer.Write([]byte("d"))
	if !buffer.Truncated() || string(buffer.Bytes()) != "abc" {
		t.Fatal("real overflow was not retained")
	}
}
