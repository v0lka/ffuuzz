package mutate

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"github.com/rs/zerolog"

	"ffuuzz/internal/replayer"
)

func TestURIMutationContract(t *testing.T) {
	ex := protocolExchange("text/plain", "body")
	ex.Request.Path = "/api/a%2Fb/%D0%B0"
	ex.Request.Query = "z=%2f&tag=one&tag=two&flag&x=a+b"
	for _, op := range allURIOps {
		t.Run(op, func(t *testing.T) {
			m := &URIMutator{MaxURLLen: 512, EnabledOps: []string{op}}
			assertReproducible(t, m, ex)
			for seed := int64(0); seed < 50; seed++ {
				r := m.Mutate(ex, newRNG(seed), 1)
				if r.Status != MutationApplied {
					if len(r.Operators) != 0 || !reflect.DeepEqual(r.Exchange, ex) {
						t.Fatal("unapplied mutation must preserve input without operators")
					}
					continue
				}
				if len(r.Operators) != 1 || len(r.Changes) != 1 || r.Changes[0].OldValue == r.Changes[0].NewValue {
					t.Fatal("applied mutation needs evidence of one changed field")
				}
				if uriTargetLength(r.Exchange) > 512 || !strings.HasPrefix(r.Exchange.Request.Path, "/") {
					t.Fatal("invalid path or URL budget")
				}
				u, err := url.Parse("http://fixture.invalid" + r.Exchange.Request.Path)
				if err != nil || u.RawQuery != "" || u.Fragment != "" {
					t.Fatal("semantic path changed query or fragment")
				}
				if _, err := url.QueryUnescape(r.Exchange.Request.Query); err != nil {
					t.Fatal("semantic query contains invalid escapes")
				}
			}
		})
	}
}

func TestURIQueryPreservesOccurrencesAndEscaping(t *testing.T) {
	ex := makeEx("GET", "/api", "z=%2f&tag=one&tag=two&flag&x=a+b")
	m := &URIMutator{EnabledOps: []string{"query_param"}}
	original := strings.Split(ex.Request.Query, "&")
	for seed := int64(0); seed < 100; seed++ {
		r := m.Mutate(ex, newRNG(seed), 1)
		parts := strings.Split(r.Exchange.Request.Query, "&")
		// Adding/duplicating appends a field; replacing affects one original
		// occurrence. Other raw fields keep their positions and representation.
		changed := 0
		for i, field := range original {
			if parts[i] != field {
				changed++
			}
		}
		if changed > 1 || len(parts) < len(original) {
			t.Fatal("unrelated query fields were collapsed or reordered")
		}
		if r.Exchange.Request.Path != ex.Request.Path {
			t.Fatal("query mutation changed path")
		}
	}
}

func TestURISkipAndGenerationErrors(t *testing.T) {
	ex := makeEx("GET", "/", "")
	m := &URIMutator{MaxURLLen: 1, EnabledOps: []string{"long_value"}}
	r := m.Mutate(ex, newRNG(1), 1)
	if r.Status != MutationNoOp || len(r.Operators) != 0 || !reflect.DeepEqual(r.Exchange, ex) {
		t.Fatal("single-byte URL budget must produce an honest no-op")
	}
	for _, intensity := range []float64{0, -1, math.NaN()} {
		r = m.Mutate(ex, newRNG(1), intensity)
		if r.Status != MutationSkipped || len(r.Operators) != 0 {
			t.Fatal("disabled mutation was applied")
		}
	}
	if m.Mutate(ex, nil, 1).Status != MutationSkipped {
		t.Fatal("nil RNG must be skipped")
	}
	m = &URIMutator{EnabledOps: []string{"unknown"}}
	if m.Mutate(ex, newRNG(1), 1).Status != MutationGenerationError {
		t.Fatal("unknown operator must be reported")
	}
}

func TestURIMutationsReachWireUnchanged(t *testing.T) {
	received := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		received <- req.RequestURI
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	rep := replayer.New(server.Client(), zerolog.Nop())
	ex := makeEx("GET", "/api/a%2Fb", "tag=one&tag=two&z=%2f")
	for _, malformed := range []bool{false, true} {
		for _, op := range allURIOps {
			m := &URIMutator{MaxURLLen: 512, EnabledOps: []string{op}, AllowMalformed: malformed}
			for seed := int64(0); seed < 12; seed++ {
				r := m.Mutate(ex, newRNG(seed), 1)
				if r.Status != MutationApplied {
					continue
				}
				result := rep.ReplayExchange(context.Background(), r.Exchange, server.URL, nil)
				if result.Err != nil {
					t.Fatalf("%s could not be sent: %v", op, result.Err)
				}
				want := r.Exchange.Request.Path
				if r.Exchange.Request.Query != "" {
					want += "?" + r.Exchange.Request.Query
				}
				got := <-received
				if got != want {
					t.Fatalf("%s wire target %q differs from planned %q", op, got, want)
				}
				if malformed && op == "percent_encoding" {
					if r.Changes[0].Mode != "malformed" {
						t.Fatal("malformed mode was not recorded")
					}
					if _, err := url.QueryUnescape(r.Exchange.Request.Query); err == nil {
						t.Fatal("malformed probe did not contain invalid encoding")
					}
				}
			}
		}
	}
}

func FuzzURIMutatorContract(f *testing.F) {
	f.Add("/api/a%2Fb", "tag=one&tag=two", int64(1), 512)
	f.Add("/", "", int64(2), 1)
	f.Add("/bad%", "bad=%", int64(3), 128)
	f.Fuzz(func(t *testing.T, path, query string, seed int64, budget int) {
		if len(path)+len(query) > 4096 {
			return
		}
		budget = 1 + int(uint(budget)%4096)
		ex := makeEx("GET", path, query)
		m := &URIMutator{MaxURLLen: budget}
		r := m.Mutate(ex, newRNG(seed), 1)
		if r.Status == MutationApplied {
			if uriTargetLength(r.Exchange) > budget || len(r.Changes) == 0 {
				t.Fatal("applied mutation violates budget or evidence contract")
			}
		} else if len(r.Operators) != 0 || !reflect.DeepEqual(r.Exchange, ex) {
			t.Fatal("unapplied mutation modified input")
		}
		if !reflect.DeepEqual(r, m.Mutate(ex, newRNG(seed), 1)) {
			t.Fatal("URI mutation is not reproducible")
		}
	})
}
