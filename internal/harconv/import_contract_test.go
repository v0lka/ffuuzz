package harconv

import (
	"bytes"
	"encoding/base64"
	"io"
	"mime"
	"mime/multipart"
	"strings"
	"testing"
)

func TestHARReconstructsMultipartAndTimingWithoutDoubleCountingSSL(t *testing.T) {
	data := []byte(`{"log":{"version":"1.2","entries":[{"startedDateTime":"2026-01-01T00:00:00Z","request":{"method":"POST","url":"https://example.test/upload","postData":{"mimeType":"multipart/form-data","params":[{"name":"tag","value":"one"},{"name":"tag","value":"two"}]}},"response":{"status":200},"timings":{"connect":10,"ssl":7,"wait":5}}]}}`)
	sessions, _, err := Parse(data, Options{})
	if err != nil {
		t.Fatal(err)
	}
	ex := sessions[0].Entries[0]
	if ex.DurationMs != 15 {
		t.Fatal("SSL counted twice", ex.DurationMs)
	}
	body, _ := base64.StdEncoding.DecodeString(ex.Request.BodyB64)
	_, params, err := mime.ParseMediaType(ex.Request.Headers["Content-Type"][0])
	if err != nil {
		t.Fatal(err)
	}
	reader := multipart.NewReader(bytes.NewReader(body), params["boundary"])
	var values []string
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		content, _ := io.ReadAll(part)
		if part.FormName() != "tag" {
			t.Fatal(part.FormName())
		}
		values = append(values, string(content))
	}
	if strings.Join(values, ",") != "one,two" {
		t.Fatal(values)
	}
	second, _, err := Parse(data, Options{})
	if err != nil || second[0].ID != sessions[0].ID || second[0].Entries[0].Request.BodyB64 != ex.Request.BodyB64 {
		t.Fatal("multipart import is nondeterministic")
	}
}

func TestHARFilteringChangesIdentityWhenSessionContentChanges(t *testing.T) {
	data := []byte(`{"log":{"version":"1.2","entries":[{"startedDateTime":"2026-01-01T00:00:00Z","request":{"method":"GET","url":"https://example.test/same?token=keep"},"response":{"status":200}},{"startedDateTime":"2026-01-01T00:00:01Z","request":{"method":"GET","url":"https://example.test/same?token=drop"},"response":{"status":200}}]}}`)
	complete, _, err := Parse(data, Options{})
	if err != nil {
		t.Fatal(err)
	}
	filtered, stats, err := Parse(data, Options{ExcludePatterns: []string{"*token=drop"}})
	if err != nil {
		t.Fatal(err)
	}
	if complete[0].ID == filtered[0].ID || stats.Filtered != 1 || len(filtered[0].Entries) != 1 {
		t.Fatal("changed contents reused a skipped session ID")
	}
}

func TestHARRejectsUnsupportedInput(t *testing.T) {
	for _, url := range []string{"ftp://example.test:123/test", "http://user:pass@example.test/test", "http://example.test:99999/test"} {
		data := []byte(`{"log":{"version":"1.2","entries":[{"startedDateTime":"2026-01-01T00:00:00Z","request":{"method":"GET","url":"` + url + `"},"response":{"status":200}}]}}`)
		if _, _, err := Parse(data, Options{}); err == nil {
			t.Fatal("unsupported origin accepted")
		}
	}
}

func TestHARMissingBodiesRemainMarkedIncomplete(t *testing.T) {
	data := []byte(`{"log":{"version":"1.2","entries":[{"startedDateTime":"2026-01-01T00:00:00Z","request":{"method":"POST","url":"https://example.test/test","bodySize":12},"response":{"status":200,"content":{"size":20}}}]}}`)
	sessions, _, err := Parse(data, Options{})
	if err != nil {
		t.Fatal(err)
	}
	ex := sessions[0].Entries[0]
	if !ex.Request.BodyTruncated || !ex.Response.BodyTruncated {
		t.Fatal("missing HAR bodies passed as complete")
	}
}
