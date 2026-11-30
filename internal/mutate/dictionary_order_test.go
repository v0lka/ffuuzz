package mutate

import (
	"encoding/json"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"ffuuzz/internal/model"
)

// Case folding may merge keys, but it must not randomize seeded value selection.
func TestDictionaryCaseMergingIsDeterministic(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dictionary.json")
	if err := os.WriteFile(path, []byte(`{"global":{"X-Probe":["first"],"x-probe":["second"]},"endpoints":{"/probe":{"X-Probe":["third"],"x-probe":["fourth"]}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, source := range []string{"file", "corpus"} {
		t.Run(source, func(t *testing.T) {
			var previous []byte
			for range 100 {
				d := NewDictionary()
				want := []string{"first", "second", "third", "fourth"}
				if source == "file" {
					if err := d.LoadFromFile(path); err != nil {
						t.Fatal(err)
					}
				} else {
					want = want[:2]
					d.ExtractFromTraffic([]model.RecordingSession{{Entries: []model.Exchange{{Request: model.RequestData{Path: "/probe", Headers: map[string][]string{"X-Probe": {"first"}, "x-probe": {"second"}}}}}}})
				}
				if got := d.ValuesForHeader("/probe", "X-PROBE"); !reflect.DeepEqual(got, want) {
					t.Fatal("unstable order", got)
				}
				m := HeaderMutator{UserDict: d, EnabledOps: []string{"dict_substitute"}}
				result := m.Mutate(model.Exchange{Request: model.RequestData{Method: "GET", Path: "/probe", Headers: map[string][]string{"X-Probe": {"seed"}}}}, rand.New(rand.NewSource(1)), 1)
				encoded, err := json.Marshal(result)
				if err != nil {
					t.Fatal(err)
				}
				if previous != nil && string(encoded) != string(previous) {
					t.Fatal("seeded mutation changed")
				}
				previous = encoded
			}
		})
	}
}
