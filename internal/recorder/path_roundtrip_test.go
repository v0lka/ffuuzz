package recorder

import (
	"ffuuzz/internal/httputil"
	"net/http"
	"testing"
)

// Encoded separators and Unicode must survive capture and request construction.
func TestCapturePathRoundTrip(t *testing.T) {
	for _, path := range []string{"/files/a%2Fb", "/x/a%3Fb%23c", "/x/a%25b", "/a//b/", "/%D0%BF%D1%83%D1%82%D1%8C", "/путь"} {
		original, err := http.NewRequest("GET", "http://example.test"+path+"?mode=raw", nil)
		if err != nil {
			t.Fatal(err)
		}
		ex := TxRecordToExchange(TxRecord{URL: original.URL.String()})
		replayed, err := http.NewRequest("GET", httputil.RequestURL("http://example.test", ex.Request.Path, ex.Request.Query, ex.Request.ForceQuery), nil)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if replayed.URL.RequestURI() != original.URL.RequestURI() {
			t.Fatalf("%s became %s", original.URL.RequestURI(), replayed.URL.RequestURI())
		}
	}
}

// Empty and absent queries differ on the wire even though both have no parameters.
func TestCaptureEmptyQueryRoundTrip(t *testing.T) {
	for _, suffix := range []string{"", "?", "?a=1", "??"} {
		original, err := http.NewRequest("GET", "http://example.test/action"+suffix, nil)
		if err != nil {
			t.Fatal(err)
		}
		ex := TxRecordToExchange(TxRecord{URL: original.URL.String()})
		tx := ExchangeToTxRecord(ex, "http://example.test")
		if tx.URL != original.URL.String() || ex.Request.ForceQuery != original.URL.ForceQuery {
			t.Fatalf("query marker changed: %q -> %q", original.URL.String(), tx.URL)
		}
	}
}
