package api

import (
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/fstest"
)

// Static assets fail strictly while dotted client routes keep SPA deep links working.
func TestSPAMissingAssetsDoNotBecomeSuccessfulHTML(t *testing.T) {
	files := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<html>index</html>")}, "assets/app.js": &fstest.MapFile{Data: []byte("console.log(1)")}, "assets/style.css": &fstest.MapFile{Data: []byte("body{}")}, "folder/item": &fstest.MapFile{Data: []byte("item")}}
	server := newTestServer(t, func(cfg *testServerConfig) { cfg.WebFS = files })
	for _, tc := range []struct {
		path        string
		status      int
		contentType string
	}{
		{"/ui/assets/missing.js", 404, ""}, {"/ui/assets/missing.css", 404, ""}, {"/ui/assets/missing.map", 404, ""}, {"/ui/assets/", 404, ""},
		{"/ui/assets/app.js", 200, "application/javascript"}, {"/ui/assets/style.css", 200, "text/css"},
		{"/ui/some/page", 200, "text/html; charset=utf-8"}, {"/ui/some/name.v1", 200, "text/html; charset=utf-8"}, {"/ui/folder", 200, "text/html; charset=utf-8"}, {"/ui/", 200, "text/html; charset=utf-8"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			response := httptest.NewRecorder()
			server.router.ServeHTTP(response, httptest.NewRequest("GET", tc.path, nil))
			if response.Code != tc.status || response.Header().Get("Content-Type") != tc.contentType {
				t.Fatal(response.Code, response.Header(), response.Body.String())
			}
			if tc.status == 404 && response.Header().Get("Cache-Control") != "" {
				t.Fatal("missing asset received a success cache policy")
			}
		})
	}
}

type failingFrontendFS struct {
	fs.FS
	name             string
	openErr, statErr error
}

func (f failingFrontendFS) Open(name string) (fs.File, error) {
	if name == f.name && f.openErr != nil {
		return nil, f.openErr
	}
	file, err := f.FS.Open(name)
	if err == nil && name == f.name && f.statErr != nil {
		return failingFrontendFile{file, f.statErr}, nil
	}
	return file, err
}

type failingFrontendFile struct {
	fs.File
	err error
}

func (f failingFrontendFile) Stat() (fs.FileInfo, error) { return nil, f.err }

// Filesystem faults must not be hidden by a successful index response or expose private errors.
func TestSPAFilesystemFailuresDoNotFallback(t *testing.T) {
	files := fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<html>index</html>")}, "assets/app.js": &fstest.MapFile{Data: []byte("code")}}
	private := errors.New("private filesystem path")
	for _, tc := range []struct {
		name, path       string
		openErr, statErr error
	}{
		{"assets/app.js", "/ui/assets/app.js", private, nil}, {"assets/app.js", "/ui/assets/app.js", nil, private},
		{"index.html", "/ui/some/page", private, nil}, {"index.html", "/ui/some/page", nil, private},
	} {
		server := newTestServer(t, func(cfg *testServerConfig) { cfg.WebFS = failingFrontendFS{files, tc.name, tc.openErr, tc.statErr} })
		response := httptest.NewRecorder()
		server.router.ServeHTTP(response, httptest.NewRequest("GET", tc.path, nil))
		if response.Code != http.StatusInternalServerError || response.Body.Len() != 0 {
			t.Fatal("filesystem error leaked or became a success", response.Code, response.Body.String())
		}
	}
	server := newTestServer(t, func(cfg *testServerConfig) { cfg.WebFS = fstest.MapFS{} })
	response := httptest.NewRecorder()
	server.router.ServeHTTP(response, httptest.NewRequest("GET", "/ui/some/page", nil))
	if response.Code != 404 {
		t.Fatal("unbuilt index was treated as success", response.Code)
	}
}
