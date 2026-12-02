package autopilotadapter

import (
	"net/http"
	"net/url"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
)

// Inventory scope decisions must match authorization of the actual escaped URL.
func TestReconEscapedPathScope(t *testing.T) {
	scope := reconScope(t)
	for _, item := range []struct {
		path    string
		allowed bool
	}{{"/users/caf%C3%A9", true}, {"/users/%61lice", true}, {"/users/admin", false}, {"/users/%2fadmin", false}, {"/users/%252fadmin", false}, {"/users/%2e%2e/private", false}} {
		u, err := url.Parse("http://fixture.test" + item.path)
		if err != nil {
			t.Fatal(err)
		}
		if allowed := scope.AuthorizeRequest(&http.Request{URL: u, Method: "GET", Header: http.Header{}}, nil) == nil; allowed != item.allowed {
			t.Fatal("test policy decision changed", item.path, allowed)
		}
		id := uuid.NewString()
		metadata := contract.ReconMetadata{Recordings: []contract.ReconRecording{{ID: id, Kind: "independent", Scheme: "http", Host: "fixture.test", Port: 80, EntryCount: 1}}, Exchanges: []contract.ReconExchange{{ID: uuid.NewString(), RecordingID: id, Sequence: 0, Method: "GET", Path: item.path, Status: 200}}}
		manifest, err := buildReconManifest(uuid.NewString(), uuid.NewString(), uuid.NewString(), []string{id}, metadata, scope)
		if err != nil || len(manifest.Exchanges) != 1 || manifest.Exchanges[0].InScope != item.allowed || manifest.Operations[0].Usable != item.allowed {
			t.Fatal("inventory changed actual scope", item.path, manifest, err)
		}
	}
}
