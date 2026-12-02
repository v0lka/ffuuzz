package mutate

import (
	"encoding/base64"
	"math/rand"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

// Unchanged categories inherit campaign bounds instead of implicit local defaults.
func TestPipelinePropagatesCrossCategoryLimits(t *testing.T) {
	largePath := "/" + strings.Repeat("p", 9000)
	largeHeader := strings.Repeat("h", 9000)
	for _, tc := range []struct {
		name    string
		config  model.MutationConfig
		request model.RequestData
	}{
		{"cors", model.MutationConfig{CORS: true, CORSOps: []string{"origin_null"}}, model.RequestData{BodyB64: base64.StdEncoding.EncodeToString([]byte(strings.Repeat("b", (1<<20)+1)))}},
		{"xml", model.MutationConfig{XMLBody: true, XML: []string{"entity_expansion"}}, model.RequestData{Headers: map[string][]string{"Content-Type": {"application/xml"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte("<root>seed</root>"))}},
		{"encoding", model.MutationConfig{Encoding: true, EncodingOps: []string{"null_percent"}}, model.RequestData{Query: "q=value"}},
		{"primitive", model.MutationConfig{PrimitiveBody: true, Primitive: []string{"bitflip"}}, model.RequestData{BodyB64: "c2VlZA=="}},
		{"auth", model.MutationConfig{Auth: true, AuthOps: []string{"csrf_remove"}}, model.RequestData{Headers: map[string][]string{"X-CSRF-Token": {"token"}}}},
		{"param", model.MutationConfig{Params: true, Param: []string{"remove"}}, model.RequestData{Query: "q=42"}},
		{"schema", model.MutationConfig{SchemaAware: true}, model.RequestData{Query: "limit=10", SchemaHints: []model.ParameterHint{{Location: "query", Name: "limit", Type: "integer", OriginalValue: "10"}}}},
		{"multipart", model.MutationConfig{MultipartBody: true, Multipart: []string{"boundary_mismatch"}, AllowMalformedMultipart: true}, model.RequestData{Headers: map[string][]string{"Content-Type": {"multipart/form-data; boundary=x"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte("--x\r\nContent-Disposition: form-data; name=\"f\"\r\n\r\nvalue\r\n--x--\r\n"))}},
		{"header_framing", model.MutationConfig{Headers: true, Header: []string{"conflicting"}, AllowMalformedHeaders: true}, model.RequestData{BodyB64: "c2VlZA=="}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.config
			cfg.MaxURLLen, cfg.MaxHdrLen, cfg.MaxBodyLen = 16384, 16384, 2<<20
			ex := model.Exchange{Request: tc.request}
			ex.Request.Method, ex.Request.Path = "POST", largePath
			if ex.Request.Headers == nil {
				ex.Request.Headers = map[string][]string{}
			}
			ex.Request.Headers["X-Large"] = []string{largeHeader}
			p := NewPipeline(cfg, PipelineResources{})
			result := p.Mutate(ex, rand.New(rand.NewSource(1)), 1)
			if result.Status != MutationApplied || !p.withinSizeLimits(result.Exchange) {
				t.Fatalf("configured candidate rejected: %s %s", result.Status, result.Reason)
			}
		})
	}
}
