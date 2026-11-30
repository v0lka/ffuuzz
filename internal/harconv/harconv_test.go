package harconv

import (
	"encoding/base64"
	"testing"
)

func TestParseHARFiltersAndConverts(t *testing.T) {
	har := []byte(`{
  "log": {"version":"1.2","entries":[
    {"startedDateTime":"2026-01-02T03:04:05Z","time":12.6,
     "request":{"method":"POST","url":"https://api.example.test:8443/users?id=7","headers":[{"name":"Content-Type","value":"application/json"}],"postData":{"mimeType":"application/json","text":"{\"name\":\"alice\"}"}},
     "response":{"status":201,"headers":[{"name":"Content-Type","value":"application/json"}],"content":{"mimeType":"application/json","text":"eyJpZCI6N30=","encoding":"base64"}},
     "timings":{"wait":10,"receive":2}},
    {"startedDateTime":"2026-01-02T03:04:06Z","time":1,"request":{"method":"GET","url":"https://api.example.test/app.js"},"response":{"status":200,"content":{"mimeType":"application/javascript","text":"x"}}},
    {"startedDateTime":"2026-01-02T03:04:07Z","time":1,"request":{"method":"OPTIONS","url":"https://api.example.test/users"},"response":{"status":204,"content":{}}}
  ]}
}`)
	sessions, stats, err := Parse(har, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if stats.Imported != 1 || stats.Filtered != 2 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if len(sessions) != 1 || len(sessions[0].Entries) != 1 {
		t.Fatalf("unexpected sessions: %+v", sessions)
	}
	ex := sessions[0].Entries[0]
	if ex.DurationMs != 13 || ex.Request.Query != "id=7" || ex.Response.Status != 201 {
		t.Fatalf("unexpected exchange: %+v", ex)
	}
	body, err := base64.StdEncoding.DecodeString(ex.Request.BodyB64)
	if err != nil || string(body) != `{"name":"alice"}` {
		t.Fatalf("unexpected request body %q err=%v", body, err)
	}
	resp, _ := base64.StdEncoding.DecodeString(ex.Response.BodyB64)
	if string(resp) != `{"id":7}` {
		t.Fatalf("unexpected response body: %q", resp)
	}
}

func TestParseHARExcludePattern(t *testing.T) {
	har := []byte(`{"log":{"version":"1.2","entries":[{"startedDateTime":"2026-01-01T00:00:00Z","request":{"method":"GET","url":"https://example.test/api/health"},"response":{"status":200,"content":{}},"time":1}]}}`)
	_, stats, err := Parse(har, Options{ExcludePatterns: []string{"*/health"}})
	if err == nil || stats.Filtered != 1 {
		t.Fatalf("expected all entries filtered, stats=%+v err=%v", stats, err)
	}
}
