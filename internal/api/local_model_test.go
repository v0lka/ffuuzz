package api

import (
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/localmodel"
)

type localModelFixture struct {
	setup, cancel, unload int
	last                  localmodel.SetupRequest
}

func (f *localModelFixture) Status() localmodel.Status {
	return localmodel.Status{State: "stopped", Models: localmodel.Catalog()}
}
func (f *localModelFixture) Setup(r localmodel.SetupRequest) (localmodel.Status, error) {
	f.setup++
	f.last = r
	return f.Status(), nil
}
func (f *localModelFixture) Cancel()       { f.cancel++ }
func (f *localModelFixture) Unload() error { f.unload++; return nil }

func TestLocalModelReadNeverPreparesOrLaunches(t *testing.T) {
	s := newTestServer(t)
	f := &localModelFixture{}
	s.localModel = f
	request := httptest.NewRequest("GET", "/api/v1/local-model", nil)
	response := httptest.NewRecorder()
	s.router.ServeHTTP(response, request)
	if response.Code != 200 || f.setup != 0 || f.cancel != 0 || f.unload != 0 {
		t.Fatal(response.Code, "read caused a side effect")
	}
	if strings.Contains(response.Body.String(), "huggingface.co") || strings.Contains(response.Body.String(), "Bearer") {
		t.Fatal("private download or connection state exposed")
	}
}

func TestLocalModelCommandsAreExplicitAndDistinct(t *testing.T) {
	s := newTestServer(t)
	f := &localModelFixture{}
	s.localModel = f
	for _, c := range []struct {
		path, body string
		status     int
	}{{"prepare", `{"model_id":"qwen3.5-9b-q5_k_m","download":false,"existing_path":"/models/selected.gguf"}`, 202}, {"cancel", "", 200}, {"unload", "", 200}} {
		r := httptest.NewRequest("POST", "/api/v1/local-model/"+c.path, strings.NewReader(c.body))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		s.router.ServeHTTP(w, r)
		if w.Code != c.status {
			t.Fatal(c.path, w.Code, w.Body.String())
		}
	}
	if f.setup != 1 || f.cancel != 1 || f.unload != 1 || f.last.Download || f.last.ExistingPath != "/models/selected.gguf" {
		t.Fatal("commands changed source or duplicated work")
	}
}
