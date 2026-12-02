package engine

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/rand"
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/mutate"
)

func TestCampaignHeaderDictionaryAndCorpusExtraction(t *testing.T) {
	var cfg model.MutationConfig
	err := json.Unmarshal([]byte(`{"headers":true,"header_operators":["dict_substitute"],"header_dictionary":{"X-Global":["global"]},"header_endpoint_dictionary":{"/users/{_}":{"X-Scope":["scoped"]}}}`), &cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := newCampaignPipeline(cfg)
	if p.Dict() == nil {
		t.Fatal("campaign dictionary unavailable")
	}
	seed := model.Exchange{Request: model.RequestData{Method: "GET", Path: "/users/123", Headers: map[string][]string{"X-Traffic": {"traffic"}}}}
	p.Dict().ExtractFromTraffic([]model.RecordingSession{{Entries: []model.Exchange{seed}}})
	ex := model.CloneExchange(seed)
	ex.Request.Headers = map[string][]string{"X-Present": {"original"}}
	seen := map[string]bool{}
	for n := int64(0); n < 700; n++ {
		r := p.Mutate(ex, rand.New(rand.NewSource(n)), 1)
		if r.Status != mutate.MutationApplied {
			continue
		}
		var values []string
		if err := json.Unmarshal([]byte(r.Changes[0].NewValue), &values); err != nil {
			t.Fatal(err)
		}
		for _, value := range values {
			seen[value] = true
		}
	}
	if !seen["global"] || !seen["scoped"] || !seen["traffic"] {
		t.Fatal("campaign/global/endpoint/traffic dictionaries did not reach mutation")
	}
}

func TestCampaignRemainingMutationWiring(t *testing.T) {
	cases := []struct{ settings, ct, body, operator string }{
		{`{"xml_body":true,"xml_operators":["xxe"],"xml_xxe_uri":"http://example.invalid/fixture","max_body_len":4096}`, "application/soap+xml", "<r/>", "xml:xxe"},
		{`{"auth":true,"auth_operators":["cookie_remove"]}`, "text/plain", "", "auth:cookie_remove"},
		{`{"cors":true,"cors_operators":["preflight"]}`, "text/plain", "body", "cors:preflight"},
		{`{"encoding":true,"encoding_operators":["overlong_utf8"],"allow_malformed_encoding":true}`, "text/plain", "hello", "encoding:overlong_utf8"},
		{`{"primitive_body":true,"primitive_operators":["byteflip"]}`, "application/octet-stream", "hello", "primitive:byteflip"},
		{`{"multipart_body":true,"multipart_operators":["boundary_mismatch"],"allow_malformed_multipart":true,"max_body_len":4096}`, "multipart/form-data; boundary=x", "--x\r\nContent-Disposition: form-data; name=\"f\"\r\n\r\nvalue\r\n--x--\r\n", "multipart:boundary_mismatch"},
	}
	for _, tt := range cases {
		var cfg model.MutationConfig
		if err := json.Unmarshal([]byte(tt.settings), &cfg); err != nil {
			t.Fatal(err)
		}
		ex := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/test", Headers: map[string][]string{"Content-Type": {tt.ct}, "Cookie": {"session=old"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(tt.body))}}
		r := newCampaignPipeline(cfg).Mutate(ex, rand.New(rand.NewSource(1)), 1)
		if r.Status != mutate.MutationApplied || len(r.Operators) != 1 || r.Operators[0] != tt.operator {
			t.Fatalf("%s config not wired: %+v", tt.operator, r)
		}
		if tt.operator == "xml:xxe" {
			b, _ := base64.StdEncoding.DecodeString(r.Exchange.Request.BodyB64)
			if !strings.Contains(string(b), "http://example.invalid/fixture") {
				t.Fatal("XXE URI not wired")
			}
		}
		cfg.MaxBodyLen = 1
		cfg.MaxURLLen = 1
		cfg.MaxHdrLen = 1
		if r = newCampaignPipeline(cfg).Mutate(ex, rand.New(rand.NewSource(1)), 1); r.Status == mutate.MutationApplied || len(r.Operators) != 0 {
			t.Fatal("campaign limits not wired")
		}
	}
}

func TestCampaignAuthSigningKeyWiring(t *testing.T) {
	key := "fixture-key"
	token := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256"}`)) + "." + base64.RawURLEncoding.EncodeToString([]byte(`{"exp":4102444800,"aud":"fixture"}`))
	mac := hmac.New(sha256.New, []byte(key))
	_, _ = mac.Write([]byte(token))
	token += "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	ex := model.Exchange{Request: model.RequestData{Method: "GET", Path: "/test", Headers: map[string][]string{"Authorization": {"Bearer " + token}}}}
	cfg := model.MutationConfig{Auth: true, AuthOps: []string{"jwt_expired"}, AuthHMACKey: key}
	r := newCampaignPipeline(cfg).Mutate(ex, rand.New(rand.NewSource(1)), 1)
	if r.Status != mutate.MutationApplied {
		t.Fatal("campaign HMAC key not wired")
	}
	cfg.AuthHMACKey = ""
	if r = newCampaignPipeline(cfg).Mutate(ex, rand.New(rand.NewSource(1)), 1); r.Status == mutate.MutationApplied {
		t.Fatal("missing key produced misleading claim probe")
	}
}

func TestCampaignMalformedJSONAndBudgetWiring(t *testing.T) {
	var cfg model.MutationConfig
	if err := json.Unmarshal([]byte(`{"json_body":true,"allow_malformed_json":true,"max_body_len":128}`), &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.JSON = []string{"invalid_number"}
	ex := model.Exchange{Request: model.RequestData{Method: "POST", Path: "/test", Headers: map[string][]string{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"n":42}`))}}
	r := newCampaignPipeline(cfg).Mutate(ex, rand.New(rand.NewSource(1)), 1)
	if r.Status != mutate.MutationApplied || r.Changes[0].Mode != "malformed" {
		t.Fatal("campaign malformed JSON opt-in did not reach pipeline")
	}
	cfg.MaxBodyLen = 1
	r = newCampaignPipeline(cfg).Mutate(ex, rand.New(rand.NewSource(1)), 1)
	if r.Status != mutate.MutationSkipped || !reflect.DeepEqual(r.Exchange, ex) || len(r.Operators) != 0 {
		t.Fatal("campaign body limit was ignored")
	}
}
