package openapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/getkin/kin-openapi/openapi2"
	"github.com/getkin/kin-openapi/openapi2conv"
	"github.com/getkin/kin-openapi/openapi3"
	"gopkg.in/yaml.v3"
)

type Options struct {
	BaseURL string
}

const (
	maxSeedStringLen uint64 = 1 << 20
	maxSeedItems     uint64 = 1024
)

type ParseResult struct {
	Document        *openapi3.T
	SourceVersion   string
	normalized      []byte
	operationPath   string
	operationMethod string
	ctx             context.Context
	rawRoot         map[string]any
}

func parse(ctx context.Context, data []byte) (result ParseResult, err error) {
	if len(data) > 10<<20 {
		return result, fmt.Errorf("OpenAPI document exceeds 10 MiB")
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return result, fmt.Errorf("empty OpenAPI document")
	}

	defer func() {
		if r := recover(); r != nil {
			result = ParseResult{}
			err = fmt.Errorf("OpenAPI parser rejected the document")
		}
	}()
	data, err = normalizeDocument(ctx, data)
	if err != nil {
		return result, err
	}

	var meta struct {
		OpenAPI string `yaml:"openapi" json:"openapi"`
		Swagger string `yaml:"swagger" json:"swagger"`
	}
	if err := yaml.Unmarshal(data, &meta); err != nil {
		return result, fmt.Errorf("decode OpenAPI header: %w", err)
	}

	// Reject ambiguous version declarations before selecting a parser.
	if meta.Swagger != "" && meta.Swagger != "2.0" {
		return result, fmt.Errorf("unsupported Swagger version")
	}
	if meta.Swagger != "" && meta.OpenAPI != "" {
		return result, fmt.Errorf("ambiguous API version fields")
	}
	if meta.Swagger == "2.0" {

		var raw any
		if err := yaml.Unmarshal(data, &raw); err != nil {
			return result, fmt.Errorf("parse Swagger 2.0 YAML/JSON: %w", err)
		}
		normalized, err := json.Marshal(raw)
		if err != nil {
			return result, fmt.Errorf("normalize Swagger 2.0: %w", err)
		}
		var doc2 openapi2.T
		if err := json.Unmarshal(normalized, &doc2); err != nil {
			return result, fmt.Errorf("parse Swagger 2.0: %w", err)
		}
		doc3, err := openapi2conv.ToV3(&doc2)
		if err != nil {
			return result, fmt.Errorf("convert Swagger 2.0 to OpenAPI 3.x: %w", err)
		}
		if err := validateAPIDocument(ctx, doc3); err != nil {
			return result, fmt.Errorf("validate converted OpenAPI: %w", err)
		}
		return ParseResult{Document: doc3, SourceVersion: "2.0"}, ctx.Err()
	}

	if !strings.HasPrefix(meta.OpenAPI, "3.0.") && !strings.HasPrefix(meta.OpenAPI, "3.1.") {
		return result, fmt.Errorf("unsupported OpenAPI version %q", meta.OpenAPI)
	}

	loader := openapi3.NewLoader()
	loader.IsExternalRefsAllowed = false
	loader.Context = ctx
	sdkData := data
	if strings.HasPrefix(meta.OpenAPI, "3.1.") {
		sdkData, err = sdkSchemaView(data)
		if err != nil {
			return result, err
		}
	}
	doc, err := loader.LoadFromData(sdkData)
	if err != nil {
		return result, fmt.Errorf("parse OpenAPI 3.x: %w", err)
	}
	if !strings.HasPrefix(doc.OpenAPI, "3.0.") && !strings.HasPrefix(doc.OpenAPI, "3.1.") {
		return result, fmt.Errorf("unsupported OpenAPI version %q", doc.OpenAPI)
	}
	if err := validateAPIDocument(ctx, doc); err != nil {
		return result, fmt.Errorf("validate OpenAPI: %w", err)
	}
	return ParseResult{Document: doc, SourceVersion: doc.OpenAPI, normalized: data}, ctx.Err()
}
