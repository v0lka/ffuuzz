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
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/recorder"
	"github.com/rs/zerolog"
)

// Sealing cannot wait for a blocked upload or expose its mutable capture buffer.
func TestRequestCaptureSealOwnsBytesWithoutWaiting(t *testing.T) {
	reader, writer := io.Pipe()
	defer func() { _ = reader.Close() }()
	defer func() { _ = writer.Close() }()
	capture := newRequestCapture(reader, 3, 10)
	done := make(chan error, 1)
	go func() {
		var data [3]byte
		_, err := capture.Read(data[:])
		done <- err
	}()
	data, incomplete := capture.seal()
	if len(data) != 0 || !incomplete {
		t.Fatal("pending upload marked complete", data, incomplete)
	}
	if _, err := writer.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	data, incomplete = capture.seal()
	if len(data) != 0 || !incomplete {
		t.Fatal("sealed capture was changed by late reads", data, incomplete)
	}

	capture = newRequestCapture(io.NopCloser(strings.NewReader("abc")), 3, 10)
	var buffer [3]byte
	if _, err := io.ReadFull(capture, buffer[:]); err != nil {
		t.Fatal(err)
	}
	data, incomplete = capture.seal()
	if string(data) != "abc" || incomplete {
		t.Fatal("known-length complete upload changed", string(data), incomplete)
	}
	data[0] = 'x'
	if again, _ := capture.seal(); string(again) != "abc" {
		t.Fatal("snapshot aliases the retained buffer", string(again))
	}
}

func TestRequestCaptureCompletenessAndLimit(t *testing.T) {
	for _, item := range []struct {
		name       string
		expected   int64
		limit      int
		incomplete bool
		want       string
	}{{"known", 3, 10, false, "abc"}, {"unknown", -1, 10, false, "abc"}, {"short", 4, 10, true, "abc"}, {"bounded", 3, 2, true, "ab"}} {
		t.Run(item.name, func(t *testing.T) {
			capture := newRequestCapture(io.NopCloser(strings.NewReader("abc")), item.expected, item.limit)
			if _, err := io.Copy(io.Discard, capture); err != nil {
				t.Fatal(err)
			}
			data, incomplete := capture.seal()
			if string(data) != item.want || incomplete != item.incomplete {
				t.Fatal("wrong capture", string(data), incomplete)
			}
		})
	}
}

type earlyUploadBody struct{ remaining int }

func (b *earlyUploadBody) Read(p []byte) (int, error) {
	if b.remaining == 0 {
		return 0, io.EOF
	}
	n := min(len(p), 8192, b.remaining)
	for i := range n {
		p[i] = 'x'
	}
	b.remaining -= n
	return n, nil
}
func (*earlyUploadBody) Close() error { return nil }

// An actual transport may still read the upload after receiving an early 413.
func TestEarlyResponseMarksIncompleteRequest(t *testing.T) {
	var got *recorder.TxRecord
	proxy := New(Config{Recorder: responseCapture{record: func(tx *recorder.TxRecord) error { got = tx; return nil }}, MaxBodyBytes: 1 << 20, Logger: zerolog.Nop(), ForwardTimeout: time.Second})
	defer proxy.cancel()
	var peers sync.WaitGroup
	proxy.transport.DialContext = func(context.Context, string, string) (net.Conn, error) {
		client, server := net.Pipe()
		peers.Add(1)
		go func() {
			defer peers.Done()
			defer func() { _ = server.Close() }()
			if _, err := http.ReadRequest(bufio.NewReader(server)); err != nil {
				return
			}
			_, _ = io.WriteString(server, "HTTP/1.1 413 Too Large\r\nConnection: close\r\nContent-Length: 2\r\n\r\nno")
		}()
		return client, nil
	}
	request := httptest.NewRequest("POST", "http://upstream.invalid/upload", nil)
	request.Body, request.ContentLength = &earlyUploadBody{remaining: 16384}, 16384
	proxy.ServeHTTP(httptest.NewRecorder(), request)
	peers.Wait()
	if got == nil || got.RespStatus != http.StatusRequestEntityTooLarge {
		t.Fatal("early response not captured")
	}
	data, err := base64.StdEncoding.DecodeString(got.ReqBody)
	if err != nil || len(data) < int(request.ContentLength) && !got.ReqTrunc {
		t.Fatal("incomplete request marked complete", len(data), got.ReqTrunc, err)
	}
}
