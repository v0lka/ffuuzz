package triage

import (
	"testing"

	"ffuuzz/internal/model"
)

func TestAmbiguousContentTypeDoesNotSelectAnArbitraryReducer(t *testing.T) {
	for _, headers := range []map[string][]string{
		{"Content-Type": {"application/json"}, "CONTENT-TYPE": {"text/plain"}},
		{"Content-Type": {"application/json", "text/plain"}},
	} {
		for i := 0; i < 50; i++ {
			if got := GetContentType(model.RequestData{Headers: headers}); got != "" {
				t.Fatal("ambiguous content type selected", got)
			}
		}
	}
	if got := GetContentType(model.RequestData{Headers: map[string][]string{"content-TYPE": {"Application/JSON; charset=utf-8"}}}); got != "application/json" {
		t.Fatal(got)
	}
}
