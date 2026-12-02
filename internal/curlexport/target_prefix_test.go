package curlexport

import (
	"testing"

	"ffuuzz/internal/model"
)

func TestRenderRejectsEmptyBaseFragment(t *testing.T) {
	ex := model.Exchange{Request: model.RequestData{Method: "GET", Path: "/probe", Query: "q=2"}}
	if _, err := Render("https://example.test#", ex); err == nil {
		t.Fatal("fragment consumed the request path")
	}
	if _, err := Render("https://example.test/a%23b", ex); err != nil {
		t.Fatal("escaped path delimiter rejected", err)
	}
}
