package mitm

import (
	"bufio"
	"context"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/recorder"
	"github.com/rs/zerolog"
)

type failedRequestRecorder struct{ row *recorder.TxRecord }

func (r *failedRequestRecorder) Record(tx *recorder.TxRecord) error { r.row = tx; return nil }
func (*failedRequestRecorder) Close() error                         { return nil }

func TestUpstreamDisconnectRetainsRequestWithoutInventingResponse(t *testing.T) {
	rec := &failedRequestRecorder{}
	p := New(Config{Recorder: rec, MaxBodyBytes: 4096, Logger: zerolog.Nop()})
	finished := make(chan error, 1)
	p.transport = &http.Transport{DialContext: func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		go func() {
			defer func() { _ = server.Close() }()
			request, err := http.ReadRequest(bufio.NewReader(server))
			if err == nil {
				_, err = io.Copy(io.Discard, request.Body)
				_ = request.Body.Close()
			}
			finished <- err
		}()
		return client, nil
	}}
	defer p.transport.CloseIdleConnections()
	response := httptest.NewRecorder()
	p.ServeHTTP(response, httptest.NewRequest("POST", "http://example.test/probe?test=1", strings.NewReader("captured body")))
	if err := <-finished; err != nil {
		t.Fatal(err)
	}
	if response.Code != http.StatusBadGateway || rec.row == nil || rec.row.RespStatus != 0 || !rec.row.RespTrunc {
		t.Fatal("upstream error was lost or became a target response", response.Code, rec.row)
	}
	body, err := base64.StdEncoding.DecodeString(rec.row.ReqBody)
	if err != nil || string(body) != "captured body" || rec.row.ReqTrunc {
		t.Fatal("failed request body was lost", rec.row, err)
	}
}
