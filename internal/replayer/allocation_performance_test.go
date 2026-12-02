package replayer

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

// Isolate preparation allocations; the campaign benchmark covers real HTTP/files.
func BenchmarkReplayPayload(b *testing.B) {
	for _, size := range []int{1024, 65536} {
		for _, variables := range []bool{false, true} {
			b.Run(fmt.Sprintf("bytes=%d/variables=%t", size, variables), func(b *testing.B) {
				body := strings.Repeat("x", size)
				if variables {
					body += "{{token}}"
				}
				ex := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/payload", BodyB64: base64.StdEncoding.EncodeToString([]byte(body)), Headers: http.Header{"Content-Type": {"application/octet-stream"}, "X-Probe": {"value"}}}}
				wc := NewWorkerContext(0, zerolog.Nop())
				wc.Variables["token"] = "replacement"
				wc.Client.Transport = completedTransport(func(req *http.Request) (*http.Response, error) {
					_, err := io.Copy(io.Discard, req.Body)
					if err != nil {
						return nil, err
					}
					_ = req.Body.Close()
					return &http.Response{StatusCode: 204, Body: http.NoBody, Header: make(http.Header), Request: req}, nil
				})
				rep := New(nil, zerolog.Nop())
				b.ReportAllocs()
				b.SetBytes(int64(len(body)))
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					if result := rep.ReplayExchange(context.Background(), ex, "http://example.test", wc); result.Err != nil {
						b.Fatal(result.Err)
					}
				}
			})
		}
	}
}
