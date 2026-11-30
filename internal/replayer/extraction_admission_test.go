package replayer

import (
	"context"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

type extractionTestTransport func(*http.Request) (*http.Response, error)

func (f extractionTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestExtractionAdmissionBeforeTargetTraffic(t *testing.T) {
	for _, pattern := range []string{"[", `"token":"([^"]+)"`} {
		var headers []string
		client := &http.Client{Transport: extractionTestTransport(func(r *http.Request) (*http.Response, error) {
			headers = append(headers, r.Header.Get("Authorization"))
			return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"token":"fresh"}`)), Request: r}, nil
		})}
		rep := New(client, zerolog.Nop())
		session := model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/login"}}, {Request: model.RequestData{Method: "GET", Path: "/data", Headers: map[string][]string{"Authorization": {"Bearer {{token}}"}}}}}}
		results, err := rep.ReplayIsolatedSession(context.Background(), session, "http://example.test", time.Second, []model.ResponseExtractionRule{{Name: "token", Source: "body", Regex: pattern}})
		if pattern == "[" {
			if err == nil || len(headers) != 0 {
				t.Fatal("invalid extraction reached target", err, headers)
			}
			continue
		}
		defer model.ReleaseExchangeResults(results)
		if err != nil || len(results) != 2 || results[1].Err != nil {
			t.Fatal(err, results)
		}
		want := "Bearer fresh"
		if len(headers) != 2 || headers[1] != want {
			t.Fatal("reported wire behavior changed", headers)
		}
		t.Logf("regex=%q second request authorization=%q requests=%d", pattern, headers[1], len(headers))
	}
}
