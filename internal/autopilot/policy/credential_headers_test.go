package policy

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestCredentialsCannotBeDeclaredInFramingHeaders(t *testing.T) {
	for _, header := range []string{"Host", "Content-Length", "Transfer-Encoding", "Connection", "TE", "Trailer", "Upgrade", "Keep-Alive", "Expect", "Proxy-Authorization", "Proxy-Authenticate", "Proxy-Connection"} {
		doc := source()
		doc.Credentials = []credential{{Ref: "key", Destinations: []string{"https://example.test"}, Headers: []string{header}}}
		raw, _ := json.Marshal(doc)
		if _, err := Parse(raw); !errors.Is(err, ErrInvalid) {
			t.Fatal("framing header accepted as a credential", header, err)
		}
	}
}
