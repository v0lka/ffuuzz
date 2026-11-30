package mutate

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"math"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"github.com/rs/zerolog"
)

func recordedField(ex model.Exchange, locator string) string {
	switch locator {
	case "/replay_state":
		value, _ := json.Marshal(ex.ReplayState)
		return string(value)
	case "/request/http1_framing":
		return ex.Request.HTTP1Framing
	case "/request/method":
		return ex.Request.Method
	case "/request/path":
		return ex.Request.Path
	case "/request/query":
		return ex.Request.Query
	case "/request/body_b64":
		return ex.Request.BodyB64
	}
	if strings.HasPrefix(locator, "/request/headers/") {
		key := strings.TrimPrefix(locator, "/request/headers/")
		key = strings.ReplaceAll(strings.ReplaceAll(key, "~1", "/"), "~0", "~")
		value, _ := json.Marshal(ex.Request.Headers[key])
		return string(value)
	}
	return "unresolved:" + locator
}

func assertMutationEvidence(t *testing.T, ex model.Exchange, r MutationResult) {
	t.Helper()
	if r.Status != MutationApplied {
		if len(r.Operators) != 0 || r.Reason == "" || !reflect.DeepEqual(ex, r.Exchange) {
			t.Fatalf("invalid unapplied outcome: %+v", r)
		}
		return
	}
	if len(r.Operators) != 1 || len(r.Changes) == 0 || reflect.DeepEqual(ex.Request, r.Exchange.Request) {
		t.Fatalf("missing applied evidence: %+v", r)
	}
	for _, c := range r.Changes {
		if c.Family == "" || c.Mode == "" || len(c.ExpectedRules) == 0 || c.OldValue == c.NewValue || recordedField(ex, c.Locator) != c.OldValue || recordedField(r.Exchange, c.Locator) != c.NewValue {
			t.Fatalf("incorrect change evidence: %+v", c)
		}
	}
}

func TestParamOccurrencePreservation(t *testing.T) {
	const raw = "keep=%2f+%20&dup=first&flag&dup=second&tail=%41"
	for _, form := range []bool{false, true} {
		ex := protocolExchange("text/plain", "")
		if form {
			ex = protocolExchange("Application/X-Www-Form-Urlencoded; charset=UTF-8", raw)
		} else {
			ex.Request.Query = raw
		}
		m := &ParamMutator{EnabledOps: []string{"string_mutation"}, MaxURLLen: 1024, MaxBodyLen: 1024}
		seen := map[string]bool{}
		for seed := int64(0); seed < 100; seed++ {
			r := m.Mutate(ex, newRNG(seed), 1)
			assertMutationEvidence(t, ex, r)
			if r.Status != MutationApplied {
				t.Fatal(r.Reason)
			}
			changed := r.Exchange.Request.Query
			if form {
				changed = string(protocolBody(t, r.Exchange))
			}
			oldParts, newParts := strings.Split(raw, "&"), strings.Split(changed, "&")
			if len(oldParts) != len(newParts) {
				t.Fatal("repeated parameters collapsed")
			}
			count := 0
			for i := range oldParts {
				if oldParts[i] != newParts[i] {
					count++
					k, _, _ := strings.Cut(oldParts[i], "=")
					nk, _, _ := strings.Cut(newParts[i], "=")
					if k != nk {
						t.Fatal("key spelling changed")
					}
				}
			}
			if count != 1 {
				t.Fatal("multiple occurrences edited")
			}
			for _, c := range r.Changes {
				seen[c.Target] = true
			}
			if _, err := url.ParseQuery(changed); err != nil {
				t.Fatal(err)
			}
		}
		surface := "query"
		if form {
			surface = "form"
		}
		if !seen["/request/"+surface+"/parameters/dup/0"] || !seen["/request/"+surface+"/parameters/dup/1"] {
			t.Fatal("cannot address both repeated occurrences")
		}
		assertReproducible(t, m, ex)
	}
}

func TestParamAddDuplicateRemove(t *testing.T) {
	for _, op := range allParamOps {
		ex := protocolExchange("text/plain", "")
		ex.Request.Query = "a=%2f&a=two&keep=%41+%20"
		r := (&ParamMutator{EnabledOps: []string{op}}).Mutate(ex, newRNG(3), 1)
		assertMutationEvidence(t, ex, r)
		if r.Status != MutationApplied {
			t.Fatal(r.Reason)
		}
		before, _ := url.ParseQuery(ex.Request.Query)
		after, err := url.ParseQuery(r.Exchange.Request.Query)
		if err != nil {
			t.Fatal(err)
		}
		count := func(v url.Values) int {
			n := 0
			for _, x := range v {
				n += len(x)
			}
			return n
		}
		delta := count(after) - count(before)
		want := 0
		if op == "add" || op == "duplicate" {
			want = 1
		}
		if op == "remove" {
			want = -1
		}
		if delta != want {
			t.Fatalf("%s count delta=%d", op, delta)
		}
	}
	ex := protocolExchange("text/plain", "")
	ex.Request.Query = "valid=1&bad=%GG"
	r := (&ParamMutator{}).Mutate(ex, newRNG(1), 1)
	if r.Status != MutationGenerationError || r.Exchange.Request.Query != ex.Request.Query {
		t.Fatal("malformed query erased")
	}
}

type wireProbe struct {
	name string
	ex   model.Exchange
	m    ExchangeMutator
}

func remainingWireProbes(t *testing.T) []wireProbe {
	var probes []wireProbe
	add := func(category string, ops []string, ex model.Exchange, factory func(string) ExchangeMutator) {
		for _, op := range ops {
			probes = append(probes, wireProbe{category + ":" + op, ex, factory(op)})
		}
	}
	add("param", allParamOps, protocolExchange("application/x-www-form-urlencoded", "a=one&a=two&keep=%2f+%20"), func(op string) ExchangeMutator { return &ParamMutator{EnabledOps: []string{op}, MaxBodyLen: 4096} })
	primitive := protocolExchange("application/octet-stream", "abcdefghijklmnop")
	primitive.Response.BodyB64 = base64.StdEncoding.EncodeToString([]byte("ZYXWVUTSRQPONMLK"))
	add("primitive", allPrimitiveOps, primitive, func(op string) ExchangeMutator { return &PrimitiveMutator{EnabledOps: []string{op}, MaxBodyLen: 4096} })
	add("xml", allXMLOps, protocolExchange("application/soap+xml", `<?xml version="1.0"?><s:Envelope xmlns:s="urn:soap"><s:Body><r a="1">ok</r></s:Body></s:Envelope>`), func(op string) ExchangeMutator {
		return &XMLMutator{EnabledOps: []string{op}, MaxBodyLen: 4096, XXEURI: "http://example.invalid/probe"}
	})
	ct, body := multipartFixture(t)
	add("multipart", allMultipartOps, protocolExchange(ct, body), func(op string) ExchangeMutator {
		return &MultipartMutator{EnabledOps: []string{op}, MaxBodyLen: 4096, AllowMalformed: true}
	})
	auth := protocolExchange("application/x-www-form-urlencoded", "csrf_token=old&a=%2f&a=two")
	auth.Request.Headers["Cookie"] = []string{"session=old; XSRF-TOKEN=old"}
	auth.Request.Headers["X-CSRF-Token"] = []string{"old"}
	for _, op := range allAuthOps {
		ex := cloneExchange(auth)
		token := testJWT()
		if op == "jwt_expired" || op == "jwt_wrong_audience" {
			token = signedFixtureJWT([]byte("fixture-key"))
		}
		ex.Request.Headers["Authorization"] = []string{"Bearer " + token}
		probes = append(probes, wireProbe{"auth:" + op, ex, &AuthMutator{EnabledOps: []string{op}, HMACKey: []byte("fixture-key"), ConfusionKey: []byte("fixture-public-key"), MaxBodyLen: 4096}})
	}
	cors := cloneExchange(auth)
	cors.Request.Headers["Origin"] = []string{"https://trusted.example"}
	cors.Request.Headers["Authorization"] = []string{"Bearer old"}
	add("cors", allCORSOps, cors, func(op string) ExchangeMutator { return &CORSMutator{EnabledOps: []string{op}} })
	add("encoding", allEncodingOps, protocolExchange("text/plain", "hello world"), func(op string) ExchangeMutator {
		return &EncodingMutator{EnabledOps: []string{op}, MaxBodyLen: 4096, AllowMalformed: true}
	})
	query := protocolExchange("text/plain", "")
	query.Request.Query = "v=one%2Ftwo&v=second&keep=%41+%20"
	for _, op := range []string{"double_url", "null_percent", "null_double_percent"} {
		probes = append(probes, wireProbe{"encoding:query:" + op, query, &EncodingMutator{EnabledOps: []string{op}, MaxURLLen: 4096}})
	}
	return probes
}

func TestRemainingMutatorsWireAndEvidence(t *testing.T) {
	type observed struct {
		uri, method string
		body        []byte
		headers     http.Header
	}
	received := make(chan observed, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		received <- observed{r.RequestURI, r.Method, b, r.Header.Clone()}
		w.WriteHeader(204)
	}))
	defer server.Close()
	rep := replayer.New(nil, zerolog.Nop())
	for _, p := range remainingWireProbes(t) {
		t.Run(p.name, func(t *testing.T) {
			assertReproducible(t, p.m, p.ex)
			applied := 0
			for seed := int64(0); seed < 8; seed++ {
				r := p.m.Mutate(p.ex, newRNG(seed), 1)
				assertMutationEvidence(t, p.ex, r)
				if r.Status != MutationApplied {
					continue
				}
				applied++
				sent := rep.ReplayExchange(context.Background(), r.Exchange, server.URL, nil)
				if sent.Err != nil {
					t.Fatal(sent.Err)
				}
				got := <-received
				uri := r.Exchange.Request.Path
				if r.Exchange.Request.Query != "" {
					uri += "?" + r.Exchange.Request.Query
				}
				if got.uri != uri || got.method != r.Exchange.Request.Method || !reflect.DeepEqual(got.body, protocolBody(t, r.Exchange)) {
					t.Fatal("wire differs from mutation")
				}
				for _, name := range []string{"Authorization", "Cookie", "Origin", "Access-Control-Request-Method", "Content-Type"} {
					values := []string(nil)
					for k, v := range r.Exchange.Request.Headers {
						if strings.EqualFold(k, name) {
							values = append(values, v...)
						}
					}
					if !reflect.DeepEqual(got.headers.Values(name), values) {
						t.Fatalf("%s wire differs: %v vs %v", name, got.headers.Values(name), values)
					}
				}
				if p.name == "cors:preflight" && (got.headers.Get("Cookie") != "" || got.headers.Get("Authorization") != "") {
					t.Fatal("preflight sent credentials")
				}
			}
			if applied == 0 {
				t.Fatal("operator never applicable to fixture")
			}
		})
	}
}

func TestRemainingGuardsBudgetsAndConcurrency(t *testing.T) {
	for _, p := range remainingWireProbes(t) {
		for _, intensity := range []float64{0, -1, math.NaN()} {
			r := p.m.Mutate(p.ex, newRNG(1), intensity)
			assertMutationEvidence(t, p.ex, r)
			if r.Status != MutationSkipped {
				t.Fatal("intensity guard missing")
			}
		}
		r := p.m.Mutate(p.ex, nil, 1)
		assertMutationEvidence(t, p.ex, r)
	}
	ex := protocolExchange("application/octet-stream", "hello")
	ex.Request.Headers["Content-Length"] = []string{"5"}
	for _, m := range []ExchangeMutator{&PrimitiveMutator{MaxBodyLen: 1}, &EncodingMutator{MaxBodyLen: 1}, &ParamMutator{MaxURLLen: 1}, &AuthMutator{MaxHdrLen: 1}} {
		r := m.Mutate(ex, newRNG(1), 1)
		assertMutationEvidence(t, ex, r)
		if r.Status == MutationApplied {
			t.Fatal("limit ignored")
		}
	}
	splice := (&PrimitiveMutator{EnabledOps: []string{"splice"}}).Mutate(ex, newRNG(1), 1)
	if splice.Status != MutationSkipped || len(splice.Operators) != 0 {
		t.Fatal("splice fell back to another operation")
	}
	shared := NewPipeline(model.MutationConfig{Params: true, PrimitiveBody: true, Auth: true, Encoding: true, AllowMalformedEncoding: true, MaxBodyLen: 4096}, PipelineResources{})
	original := cloneExchange(ex)
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				shared.Mutate(ex, newRNG(int64(worker*50+i)), 1)
			}
		}(worker)
	}
	wg.Wait()
	if !reflect.DeepEqual(ex, original) {
		t.Fatal("concurrent pipeline changed corpus")
	}
}

func TestAllRemainingMutatorsConcurrentCorpus(t *testing.T) {
	for _, p := range remainingWireProbes(t) {
		t.Run(p.name, func(t *testing.T) {
			original := cloneExchange(p.ex)
			var wg sync.WaitGroup
			for worker := 0; worker < 4; worker++ {
				wg.Add(1)
				go func(worker int) {
					defer wg.Done()
					for n := 0; n < 12; n++ {
						p.m.Mutate(p.ex, newRNG(int64(worker*12+n)), 1)
					}
				}(worker)
			}
			wg.Wait()
			if !reflect.DeepEqual(p.ex, original) {
				t.Fatal("concurrent mutator changed shared corpus")
			}
		})
	}
}

func TestMalformedOptInsAndExplicitPrimitive(t *testing.T) {
	ct, body := multipartFixture(t)
	ex := protocolExchange(ct, body)
	for _, op := range malformedMultipartOps {
		r := (&MultipartMutator{EnabledOps: []string{op}}).Mutate(ex, newRNG(1), 1)
		if r.Status != MutationSkipped || len(r.Operators) != 0 {
			t.Fatal("malformed multipart enabled implicitly")
		}
	}
	ex = protocolExchange("application/json", `{"n":42}`)
	for _, op := range malformedEncodingOps {
		r := (&EncodingMutator{EnabledOps: []string{op}}).Mutate(ex, newRNG(1), 1)
		if r.Status != MutationSkipped || len(r.Operators) != 0 {
			t.Fatal("malformed encoding enabled implicitly")
		}
	}
	disabled := NewPipeline(model.MutationConfig{}, PipelineResources{}).Mutate(ex, newRNG(1), 1)
	if disabled.Status != MutationSkipped || !reflect.DeepEqual(disabled.Exchange, ex) {
		t.Fatal("disabled pipeline has hidden fallback")
	}
	r := NewPipeline(model.MutationConfig{PrimitiveBody: true, Primitive: []string{"bitflip"}}, PipelineResources{}).Mutate(ex, newRNG(1), 1)
	if r.Status != MutationApplied || r.Operators[0] != "primitive:bitflip" || r.Changes[0].Mode != "raw" {
		t.Fatal("explicit primitive mode ignored")
	}
	for _, m := range []ExchangeMutator{&ParamMutator{EnabledOps: []string{"typo"}}, &PrimitiveMutator{EnabledOps: []string{"typo"}}, &XMLMutator{EnabledOps: []string{"typo"}}, &MultipartMutator{EnabledOps: []string{"typo"}}, &AuthMutator{EnabledOps: []string{"typo"}}, &CORSMutator{EnabledOps: []string{"typo"}}, &EncodingMutator{EnabledOps: []string{"typo"}}} {
		r = m.Mutate(ex, newRNG(1), 1)
		if r.Status != MutationGenerationError || len(r.Operators) != 0 {
			t.Fatal("unknown operator silently enabled another operation")
		}
	}
}

func TestPipelineSingleOperationAndExplicitCombinations(t *testing.T) {
	ex := protocolExchange("application/json", `{"s":"hello"}`)
	ex.Request.Query = "a=one&a=two"
	cfg := model.MutationConfig{JSONBody: true, JSON: []string{"string_mutation"}, Headers: true, Header: []string{"add"}, PathQuery: true, URI: []string{"slash_manipulation"}}
	p := NewPipeline(cfg, PipelineResources{})
	seen := map[string]bool{}
	for seed := int64(0); seed < 80; seed++ {
		r := p.Mutate(ex, newRNG(seed), 1)
		if r.Status != MutationApplied || len(r.Operators) != 1 {
			t.Fatal("default pipeline combined operations")
		}
		category, _, _ := strings.Cut(r.Operators[0], ":")
		seen[category] = true
	}
	if len(seen) != 3 {
		t.Fatal("a category starves others")
	}
	cfg.CombineMutations = true
	r := NewPipeline(cfg, PipelineResources{}).Mutate(ex, newRNG(4), 1)
	if len(r.Operators) != 3 {
		t.Fatal("explicit combination ignored")
	}
}

func TestSequenceContractAndBudgets(t *testing.T) {
	exs := []model.Exchange{protocolExchange("text/plain", "one"), protocolExchange("text/plain", "two"), protocolExchange("text/plain", "three")}
	for i := range exs {
		exs[i].Request.Query = "q=old"
		exs[i].Request.Path = []string{"/one", "/two", "/three"}[i]
	}
	original := copyExchanges(exs)
	for _, op := range AllSeqOps {
		m := &SeqMutator{EnabledOps: []string{op}, MaxExchanges: 4, StepMutator: &ParamMutator{EnabledOps: []string{"string_mutation"}}}
		for seed := int64(0); seed < 40; seed++ {
			a, b := m.Mutate(exs, newRNG(seed), 1), m.Mutate(exs, newRNG(seed), 1)
			if !reflect.DeepEqual(a, b) || !reflect.DeepEqual(exs, original) {
				t.Fatal("sequence nondeterministic or aliases input")
			}
			if a.Status != MutationApplied || len(a.Operators) != 1 || len(a.Changes) == 0 || len(a.Exchanges) > 4 {
				t.Fatal("sequence contract")
			}
			if op == "drop" && a.Exchanges[0].Request.Path != "/one" {
				t.Fatal("drop removed preparation step")
			}
			a.Exchanges[0].Request.Headers["X-Unrelated"] = []string{"changed"}
			if !reflect.DeepEqual(exs, original) {
				t.Fatal("sequence output aliases input")
			}
		}
	}
	for _, m := range []*SeqMutator{{EnabledOps: []string{"duplicate"}, MaxExchanges: 3}, {EnabledOps: []string{"perstep"}}, {EnabledOps: []string{"typo"}}} {
		r := m.Mutate(exs, newRNG(1), 1)
		if r.Status == MutationApplied || len(r.Operators) != 0 || r.Reason == "" || !reflect.DeepEqual(r.Exchanges, exs) {
			t.Fatal("sequence rejection changed input")
		}
	}
	if r := (&SeqMutator{}).Mutate(exs, newRNG(1), 0); r.Status != MutationSkipped {
		t.Fatal("sequence ignores zero intensity")
	}
}

func TestAuthCookiesSurviveReplayAndRedirect(t *testing.T) {
	got := make(chan string, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.Header.Get("Cookie")
		if r.URL.Path == "/start" {
			http.SetCookie(w, &http.Cookie{Name: "session", Value: "replacement", Path: "/"})
			http.Redirect(w, r, "/end", http.StatusFound)
		} else {
			w.WriteHeader(204)
		}
	}))
	defer server.Close()
	wc := replayer.NewWorkerContext(time.Second, zerolog.Nop())
	u, _ := url.Parse(server.URL)
	wc.CookieJar.SetCookies(u, []*http.Cookie{{Name: "session", Value: "jar", Path: "/"}})
	ex := protocolExchange("text/plain", "")
	ex.Request.Path = "/start"
	ex.Request.Headers["Cookie"] = []string{"session=recorded"}
	r := (&AuthMutator{EnabledOps: []string{"cookie_remove"}}).Mutate(ex, newRNG(1), 1)
	rep := replayer.New(nil, zerolog.Nop())
	if sent := rep.ReplayExchange(context.Background(), r.Exchange, server.URL, wc); sent.Err != nil {
		t.Fatal(sent.Err)
	}
	firstCookie, secondCookie := <-got, <-got
	if firstCookie != "" || secondCookie != "" {
		t.Fatal("jar or redirect restored removed cookie")
	}
	if cookies := wc.CookieJar.Cookies(u); len(cookies) != 1 || cookies[0].Value != "jar" || wc.Client.Jar != wc.CookieJar {
		t.Fatal("probe altered worker jar")
	}
	ex.Request.Path = "/end"
	delete(ex.Request.Headers, "Cookie")
	if sent := rep.ReplayExchange(context.Background(), ex, server.URL, wc); sent.Err != nil {
		t.Fatal(sent.Err)
	}
	if <-got != "session=jar" {
		t.Fatal("next step lost cookie jar")
	}
}

func TestAuthSignedClaimAndCSRFControls(t *testing.T) {
	key := []byte("fixture-key")
	ex := protocolExchange("text/plain", "")
	ex.Request.Headers["Authorization"] = []string{"Bearer " + signedFixtureJWT(key)}
	for _, op := range []string{"jwt_expired", "jwt_wrong_audience"} {
		m := &AuthMutator{EnabledOps: []string{op}, HMACKey: key}
		r := m.Mutate(ex, newRNG(1), 1)
		token := strings.TrimPrefix(firstHeaderValue(r.Exchange.Request.Headers, "Authorization"), "Bearer ")
		if r.Status != MutationApplied || !validHS256(strings.Split(token, "."), key) {
			t.Fatal("claim probe has invalid signature")
		}
		for _, signingKey := range [][]byte{nil, []byte("wrong-key")} {
			m.HMACKey = signingKey
			rejected := m.Mutate(ex, newRNG(1), 1)
			if rejected.Status == MutationApplied || len(rejected.Operators) != 0 {
				t.Fatal("claim probe signed with missing/wrong key")
			}
		}
	}
	form := protocolExchange("application/x-www-form-urlencoded", "keep=%2f+%20&csrf_token=one&csrf_token=two&tail=%41")
	for _, op := range []string{"csrf_remove", "csrf_mismatch"} {
		r := (&AuthMutator{EnabledOps: []string{op}}).Mutate(form, newRNG(1), 1)
		b := string(protocolBody(t, r.Exchange))
		if !strings.HasPrefix(b, "keep=%2f+%20&") || !strings.HasSuffix(b, "tail=%41") {
			t.Fatal("CSRF normalized neighboring fields")
		}
		params, err := url.ParseQuery(b)
		if err != nil {
			t.Fatal(err)
		}
		n := len(params["csrf_token"])
		if op == "csrf_remove" && n != 0 || op == "csrf_mismatch" && n != 2 {
			t.Fatal("CSRF lost repeated-field intent")
		}
	}
}

func FuzzRemainingMutationContract(f *testing.F) {
	f.Add("a=one&a=%2f+%20", []byte("hello"), int64(1))
	f.Add("bad=%ZZ", []byte{0xff, 0, 1}, int64(2))
	f.Fuzz(func(t *testing.T, query string, body []byte, seed int64) {
		if len(query) > 1024 || len(body) > 2048 {
			return
		}
		ex := protocolExchange("application/x-www-form-urlencoded", string(body))
		ex.Request.Query = query
		for _, m := range []ExchangeMutator{&ParamMutator{MaxBodyLen: 4096, MaxURLLen: 4096}, &PrimitiveMutator{MaxBodyLen: 4096}, &EncodingMutator{MaxBodyLen: 4096, MaxURLLen: 4096, AllowMalformed: true}, &AuthMutator{MaxBodyLen: 4096}} {
			a, b := m.Mutate(ex, rand.New(rand.NewSource(seed)), 1), m.Mutate(ex, rand.New(rand.NewSource(seed)), 1)
			if !reflect.DeepEqual(a, b) {
				t.Fatal("not deterministic")
			}
			assertMutationEvidence(t, ex, a)
		}
		BitFlip(append([]byte(nil), body...), -1)
		ByteFlip(append([]byte(nil), body...), -1)
		BlockDuplicate(nil, newRNG(seed))
		Splice(nil, body, nil)
	})
}
