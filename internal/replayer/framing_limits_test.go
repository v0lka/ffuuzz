package replayer

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

// Raw framing shares the configured body/target bounds with ordinary replay.
func TestFramingTransportUsesRunLimits(t *testing.T) {
	limits := model.HTTPRequestLimits{MaxURLLen: 16384, MaxBodyLen: 16 << 20, MaxHdrLen: 8192}
	transport, err := newFramingTransport(nil, "conflicting_content_length", limits, len("/prefix"))
	if err != nil {
		t.Fatal(err)
	}
	framing := transport.(*framingTransport)
	req, err := http.NewRequest("POST", "http://example.test/prefix/"+strings.Repeat("p", 9000), strings.NewReader(strings.Repeat("b", (8<<20)+1)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header["Content-Length"] = []string{"8388609", "8388610"}
	wire, err := framing.requestBytes(req)
	if err != nil || !bytes.HasPrefix(wire, []byte("POST /prefix/")) || !bytes.HasSuffix(wire, bytes.Repeat([]byte("b"), (8<<20)+1)) {
		t.Fatal("configured framing request rejected", err)
	}
	framing.maxBody = 10
	req.Body = http.NoBody
	req.Header["Content-Length"] = []string{"0", "12"}
	if _, err := framing.requestBytes(req); err == nil {
		t.Fatal("out-of-budget declared length accepted")
	}
}
