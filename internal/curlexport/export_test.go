package curlexport

import (
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

func TestExportWirePreservesBytesAndShellMetacharacters(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl executable unavailable")
	}
	body := []byte{0, 255, '\r', '\n', '\'', '$', '`', '\\', 128}
	header := "a' $(exit 17) `exit 18`"
	type received struct {
		uri, method, header, empty string
		repeat                     []string
		body                       []byte
	}
	gotCh := make(chan received, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		gotCh <- received{r.RequestURI, r.Method, r.Header.Get("X-Quote"), r.Header.Get("X-Empty"), r.Header.Values("X-Repeat"), b}
		w.WriteHeader(204)
	}))
	defer srv.Close()
	ex := model.Exchange{RequestID: "r1", Request: model.RequestData{Method: "POST", Path: "/a/../b%2Fc", Query: "x=1&x=2&q=%27%24%28exit%209%29", BodyB64: base64.StdEncoding.EncodeToString(body), Headers: map[string][]string{"X-Quote": {header}, "X-Repeat": {"first", "second"}, "X-Empty": {""}, "Content-Type": {"application/octet-stream"}}}}
	out, err := Render(srv.URL, ex)
	if err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("sh", "-c", out.Command).CombinedOutput(); err != nil {
		t.Fatalf("exported command failed: %v: %s", err, output)
	}
	got := <-gotCh
	if got.uri != ex.Request.Path+"?"+ex.Request.Query || got.method != "POST" || got.header != header || !reflect.DeepEqual(got.repeat, []string{"first", "second"}) || !reflect.DeepEqual(got.body, body) {
		t.Fatalf("request changed: %+v", got)
	}
}

func TestExportRejectsNonReproducibleRequests(t *testing.T) {
	tests := []model.RequestData{
		{Method: "GET", Path: "/", BodyTruncated: true},
		{Method: "POST", Path: "/", HTTP1Framing: "conflicting_content_length"},
		{Method: "GET", Path: "/", BodyB64: "invalid"},
		{Method: "GET", Path: "/", Headers: map[string][]string{"X-Test": {"a\r\nb"}}},
		{Method: "GET", Path: "/", Headers: map[string][]string{"Content-Length": {"10"}}},
		{Method: "GET", Path: "/", Headers: map[string][]string{"Transfer-Encoding": {"chunked"}}},
		{Method: "GET", Path: "/bad%zz"},
	}
	for i, req := range tests {
		if _, err := Render("https://example.test", model.Exchange{Request: req}); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
}

func TestExportDoesNotMutateRequestAndReportsVariables(t *testing.T) {
	ex := model.Exchange{Request: model.RequestData{Method: "GET", Path: "/", Headers: map[string][]string{"Authorization": {"Bearer {{token}}"}}}}
	out, err := Render("https://example.test", ex)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Limitations) == 0 || ex.Request.Headers["Authorization"][0] != "Bearer {{token}}" || !strings.Contains(out.Command, "--disable") {
		t.Fatal("lost variable limitations or changed request")
	}
}

func TestLargeBinaryBodyExportsAsFileAndReplaysExactly(t *testing.T) {
	if _, err := exec.LookPath("curl"); err != nil {
		t.Skip("curl unavailable")
	}
	body := []byte(strings.Repeat("\x00\xff", 10000))
	got := make(chan []byte, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { b, _ := io.ReadAll(r.Body); got <- b; w.WriteHeader(204) }))
	defer srv.Close()
	out, err := Render(srv.URL, model.Exchange{Request: model.RequestData{Method: "POST", Path: "/", BodyB64: base64.StdEncoding.EncodeToString(body)}})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Files) != 1 || len(out.Command) > 1000 {
		t.Fatal("large body should not inflate shell argument")
	}
	dir := t.TempDir()
	file, err := base64.StdEncoding.DecodeString(out.Files[0].ContentB64)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, out.Files[0].Name), file, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("sh", "-c", out.Command)
	cmd.Dir = dir
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, b)
	}
	if !reflect.DeepEqual(<-got, body) {
		t.Fatal("binary file changed")
	}
}

// A base query consumes the recorded path; even an empty forced query is invalid.
func TestExportRejectsBaseQueries(t *testing.T) {
	for _, suffix := range []string{"?fixed=1", "?"} {
		if _, err := Render("https://example.test/api"+suffix, model.Exchange{Request: model.RequestData{Method: "GET", Path: "/users", Query: "page=2"}}); err == nil {
			t.Fatal("invalid target prefix accepted", suffix)
		}
	}
}

func TestExportEscapesPathWithoutLosingURLMetadata(t *testing.T) {
	for _, tc := range []struct {
		path, query, want string
		forceQuery        bool
	}{
		{"/a b", "", "https://example.test/a%20b", false},
		{"/a b", "", "https://example.test/a%20b?", true},
		{"/a%20b//%2f", "x=%2f&x=%2F&empty=&bare", "https://example.test/a%20b//%2f?x=%2f&x=%2F&empty=&bare", false},
		{"/{{id}}", "", "https://example.test/%7B%7Bid%7D%7D", false},
	} {
		out, err := Render("https://example.test", model.Exchange{Request: model.RequestData{Method: "GET", Path: tc.path, Query: tc.query, ForceQuery: tc.forceQuery}})
		if err != nil || !strings.Contains(out.Command, "--url "+quote(tc.want)) {
			t.Fatalf("path %q changed the URL contract: %s, %v", tc.path, out.Command, err)
		}
		if strings.Contains(tc.path, "{{") && len(out.Limitations) == 0 {
			t.Fatal("escaping hid unresolved URL variables")
		}
	}
	if _, err := Render("https://example.test", model.Exchange{Request: model.RequestData{Method: "GET", Path: "/" + strings.Repeat("é", 12<<10)}}); err == nil {
		t.Fatal("escaped URL exceeded the export budget")
	}
}
