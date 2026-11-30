package mitm

import (
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/rs/zerolog"

	"ffuuzz/internal/recorder"
)

type gzipCapture struct {
	tx *recorder.TxRecord
}

func (c *gzipCapture) Record(tx *recorder.TxRecord) error {
	c.tx = tx
	return nil
}

func (*gzipCapture) Close() error { return nil }

func compressForTest(t *testing.T, body []byte) []byte {
	t.Helper()
	var compressed bytes.Buffer
	w := gzip.NewWriter(&compressed)
	if _, err := w.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return compressed.Bytes()
}

func TestProxyGzipRecordingLimitAndFullDelivery(t *testing.T) {
	for _, tc := range []struct {
		name         string
		limit        int
		size         int
		storedLength int
		truncated    bool
		encoded      bool
		invalid      bool
	}{
		{name: "below_limit", limit: 1024, size: 128, storedLength: 128},
		{name: "exact_limit", limit: 1024, size: 1024, storedLength: 1024},
		{name: "expanded_over_default_limit", limit: 64 * 1024, size: 1 << 20, storedLength: 64 * 1024, truncated: true},
		{name: "compressed_body_over_limit", limit: 16, size: 512, storedLength: 16, truncated: true, encoded: true},
		{name: "explicit_unlimited_zero", size: 2048, storedLength: 2048},
		{name: "explicit_unlimited_negative", limit: -1, size: 2048, storedLength: 2048},
		{name: "malformed_gzip", limit: 1024, storedLength: 8, encoded: true, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plain := bytes.Repeat([]byte("a"), tc.size)
			compressed := compressForTest(t, plain)
			if tc.invalid {
				compressed = []byte("not gzip")
			}
			if tc.name == "expanded_over_default_limit" && len(compressed) >= tc.limit {
				t.Fatal("fixture must fit the compressed recording limit")
			}
			backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Encoding", "gzip")
				w.Header().Set("Content-Length", strconv.Itoa(len(compressed)))
				_, _ = w.Write(compressed)
			}))
			defer backend.Close()

			capture := &gzipCapture{}
			proxy := New(Config{Recorder: capture, MaxBodyBytes: tc.limit, Logger: zerolog.Nop()})
			defer proxy.transport.CloseIdleConnections()
			req := httptest.NewRequest(http.MethodGet, backend.URL+"/response", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			response := httptest.NewRecorder()
			proxy.ServeHTTP(response, req)

			if response.Code != http.StatusOK || response.Header().Get("Content-Encoding") != "gzip" {
				t.Fatalf("client response: status=%d encoding=%q", response.Code, response.Header().Get("Content-Encoding"))
			}
			if !bytes.Equal(response.Body.Bytes(), compressed) {
				t.Fatal("proxy changed or truncated the response sent to the client")
			}
			if response.Header().Get("Content-Length") != strconv.Itoa(len(compressed)) {
				t.Fatal("wire content length changed")
			}
			if !tc.invalid {
				reader, err := gzip.NewReader(bytes.NewReader(response.Body.Bytes()))
				if err != nil {
					t.Fatal(err)
				}
				delivered, readErr := io.ReadAll(reader)
				_ = reader.Close()
				if readErr != nil || !bytes.Equal(delivered, plain) {
					t.Fatalf("client did not receive the complete original body: %v", readErr)
				}
			}

			if capture.tx == nil {
				t.Fatal("response was not recorded")
			}
			body, err := base64.StdEncoding.DecodeString(capture.tx.RespBody)
			if err != nil {
				t.Fatal(err)
			}
			expected := plain
			expectedEncoding := ""
			if tc.encoded {
				expected = compressed
				expectedEncoding = "gzip"
			}
			if !bytes.Equal(body, expected[:tc.storedLength]) {
				t.Fatalf("recorded body length=%d, want %d with the original prefix", len(body), tc.storedLength)
			}
			if capture.tx.RespTrunc != tc.truncated {
				t.Fatalf("recorded truncated=%v, want %v", capture.tx.RespTrunc, tc.truncated)
			}
			if encoding := http.Header(capture.tx.RespHeaders).Get("Content-Encoding"); encoding != expectedEncoding {
				t.Fatalf("recorded encoding=%q, want %q", encoding, expectedEncoding)
			}
			// Plain decoded bytes cannot retain the compressed wire length.
			wantLength := ""
			if tc.encoded {
				wantLength = strconv.Itoa(len(compressed))
			}
			if got := http.Header(capture.tx.RespHeaders).Get("Content-Length"); got != wantLength {
				t.Fatalf("recorded length=%q want=%q", got, wantLength)
			}
		})
	}
}

func TestGunzipLimitedMaximumIntDoesNotOverflow(t *testing.T) {
	plain := []byte("complete body")
	body, truncated, err := gunzipLimited(compressForTest(t, plain), int(^uint(0)>>1))
	if err != nil || truncated || !bytes.Equal(body, plain) {
		t.Fatalf("maximum limit lost the body: length=%d truncated=%v error=%v", len(body), truncated, err)
	}
}
