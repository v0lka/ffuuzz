package harconv

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"reflect"
	"strings"
	"testing"
	"time"
)

func harDocument(request, response string) []byte {
	return []byte(`{"log":{"version":"1.2","entries":[{"startedDateTime":"2026-01-01T00:00:00Z","request":` + request + `,"response":` + response + `}]}}`)
}

// Extension methods and mixed-case duplicate headers retain their wire meaning.
func TestHARPreservesExtensionMethodHeaderOrderAndCookieValues(t *testing.T) {
	data := harDocument(`{"method":"customMethod","url":"https://example.test/a%2Fb?q=a+b&q=a%2Bb","headers":[{"name":"x-list","value":"first"},{"name":"X-List","value":"second"}],"cookies":[{"name":"sid","value":"hello world"}]}`, `{"status":0}`)
	rows, stats, err := Parse(data, Options{})
	if err != nil || stats.Imported != 1 {
		t.Fatal(stats, err)
	}
	req := rows[0].Entries[0].Request
	if req.Method != "customMethod" || req.Path != "/a%2Fb" || req.Query != "q=a+b&q=a%2Bb" || !reflect.DeepEqual(req.Headers["X-List"], []string{"first", "second"}) || req.Headers["Cookie"][0] != `sid="hello world"` {
		t.Fatal(req)
	}
	if rows[0].Entries[0].Response.Status != 0 {
		t.Fatal("network-failed HAR response was invented")
	}
}

func TestHARRejectsInvalidHTTPAndReconstructedMIME(t *testing.T) {
	for _, request := range []string{
		`{"method":"BAD METHOD","url":"https://example.test/a"}`,
		`{"method":"GET","url":"https://example.test/a","headers":[{"name":"Bad Name","value":"ok"}]}`,
		`{"method":"GET","url":"https://example.test/a","headers":[{"name":"X-Test","value":"safe\r\nInjected: yes"}]}`,
		`{"method":"GET","url":"https://example.test/a","cookies":[{"name":"bad;name","value":"v"}]}`,
		`{"method":"POST","url":"https://example.test/a","postData":{"mimeType":"multipart/form-data","params":[{"name":"file","fileName":"a.bin","value":"x","contentType":"text/plain\r\nInjected: yes"}]}}`,
		`{"method":"POST","url":"https://example.test/a","postData":{"mimeType":"multipart/form-data","params":[{"name":"bad\r\nname","value":"x"}]}}`,
	} {
		if _, _, err := Parse(harDocument(request, `{"status":200}`), Options{}); err == nil {
			t.Fatal("invalid metadata accepted")
		}
	}
	for _, status := range []int{-1, 99, 600} {
		if _, _, err := Parse(harDocument(`{"method":"GET","url":"https://example.test/a"}`, fmt.Sprintf(`{"status":%d}`, status)), Options{}); err == nil {
			t.Fatal("invalid response status accepted", status)
		}
	}
}

func TestHARBinaryMultipartAndEmptyFile(t *testing.T) {
	data := harDocument(`{"method":"POST","url":"https://example.test/a","postData":{"mimeType":"multipart/form-data","params":[{"name":"file","fileName":"a.bin","value":"binary-data","contentType":"application/octet-stream"}]}}`, `{"status":200}`)
	rows, _, err := Parse(data, Options{})
	if err != nil {
		t.Fatal(err)
	}
	req := rows[0].Entries[0].Request
	body, _ := base64.StdEncoding.DecodeString(req.BodyB64)
	_, parameters, _ := mime.ParseMediaType(req.Headers["Content-Type"][0])
	part, err := multipart.NewReader(bytes.NewReader(body), parameters["boundary"]).NextPart()
	if err != nil {
		t.Fatal(err)
	}
	value, _ := io.ReadAll(part)
	if string(value) != "binary-data" || part.FileName() != "a.bin" || part.Header.Get("Content-Type") != "application/octet-stream" {
		t.Fatal("reconstruction lost file metadata")
	}
	// Explicit empty content is distinct from an omitted upload payload.
	empty := bytes.Replace(data, []byte(`"value":"binary-data"`), []byte(`"value":""`), 1)
	if _, _, err := Parse(empty, Options{}); err != nil {
		t.Fatal("empty file rejected", err)
	}
	missing := bytes.Replace(data, []byte(`"value":"binary-data",`), nil, 1)
	if _, _, err := Parse(missing, Options{}); err == nil {
		t.Fatal("missing file data was silently fabricated")
	}
}

// Cancellation applies both to queued importers and to parsing a canceled call.
func TestHARContextAndPatternBudgets(t *testing.T) {
	data := harDocument(`{"method":"GET","url":"https://example.test/a"}`, `{"status":200}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := ParseContext(ctx, data, Options{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for i := 0; i < cap(parseSlots); i++ {
		parseSlots <- struct{}{}
	}
	ctx, cancel = context.WithTimeout(context.Background(), 5*time.Millisecond)
	_, _, err := ParseContext(ctx, data, Options{})
	cancel()
	for i := 0; i < cap(parseSlots); i++ {
		<-parseSlots
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	for _, patterns := range [][]string{make([]string, 65), {strings.Repeat("x", 2049)}} {
		if _, _, err := Parse(data, Options{ExcludePatterns: patterns}); err == nil {
			t.Fatal("unbounded filters accepted")
		}
	}
	_, stats, err := Parse(data, Options{ExcludePatterns: []string{"https://*.test/?"}})
	if !errors.Is(err, ErrAllFiltered) || stats.Filtered != 1 {
		t.Fatal(stats, err)
	}
	if len(parseSlots) != 0 {
		t.Fatal("canceled importer leaked a slot")
	}
}

// Group identities and chronology are stable across repeated imports.
func TestHARGroupingSortsChronologyAndSeparatesOrigins(t *testing.T) {
	var entries []json.RawMessage
	for i, target := range []string{"https://example.test:443/a", "https://example.test/a", "http://example.test/a", "https://example.test:444/a", "https://example.test/b"} {
		entries = append(entries, json.RawMessage(fmt.Sprintf(`{"startedDateTime":"2026-01-01T00:00:0%dZ","request":{"method":"GET","url":%q},"response":{"status":200}}`, 5-i, target)))
	}
	data, _ := json.Marshal(map[string]any{"log": map[string]any{"version": "1.2", "entries": entries}})
	first, stats, err := Parse(data, Options{})
	if err != nil || len(first) != 4 || stats.Imported != 5 {
		t.Fatal(stats, err)
	}
	second, _, err := Parse(data, Options{})
	if err != nil || !reflect.DeepEqual(first, second) {
		t.Fatal("repeated import changed identities")
	}
	for _, row := range first {
		for i := 1; i < len(row.Entries); i++ {
			if row.Entries[i].StartedAt.Before(row.Entries[i-1].StartedAt) {
				t.Fatal("group lost chronology")
			}
		}
	}
}

func FuzzHARImport(f *testing.F) {
	f.Add(harDocument(`{"method":"GET","url":"https://example.test/a"}`, `{"status":200}`))
	f.Add([]byte(`{"log":{"version":"1.2","entries":[]}}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 128<<10 {
			t.Skip()
		}
		rows, stats, err := Parse(data, Options{})
		if err != nil {
			return
		}
		count := 0
		for _, row := range rows {
			count += len(row.Entries)
			if row.EntryCount != len(row.Entries) {
				t.Fatal("invalid entry count")
			}
			for _, ex := range row.Entries {
				if _, err := base64.StdEncoding.DecodeString(ex.Request.BodyB64); err != nil {
					t.Fatal(err)
				}
				if _, err := base64.StdEncoding.DecodeString(ex.Response.BodyB64); err != nil {
					t.Fatal(err)
				}
			}
		}
		if count != stats.Imported || stats.Filtered+stats.Imported != stats.Entries {
			t.Fatal("inconsistent counters")
		}
	})
}
