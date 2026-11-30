package cli

import (
	"encoding/json"
	"fmt"
	"mime"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

type productWireRoute struct {
	method, path string
	responses    map[string]map[string]*jsonschema.Schema
}

// The real executable is checked against the same document as the typed client.
var productWireContracts = sync.OnceValues(func() ([]productWireRoute, error) {
	_, source, _, _ := runtime.Caller(0)
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(source), "../../specs/contracts/control-api.openapi.json"))
	if err != nil {
		return nil, err
	}
	var document map[string]any
	if err := json.Unmarshal(raw, &document); err != nil {
		return nil, err
	}
	compiler := jsonschema.NewCompiler()
	const base = "https://ffuuzz.invalid/product-control-api"
	if err := compiler.AddResource(base, document); err != nil {
		return nil, err
	}
	var routes []productWireRoute
	escape := func(value string) string { return strings.NewReplacer("~", "~0", "/", "~1").Replace(value) }
	for path, methods := range document["paths"].(map[string]any) {
		for method, operation := range methods.(map[string]any) {
			route := productWireRoute{method: strings.ToUpper(method), path: path, responses: map[string]map[string]*jsonschema.Schema{}}
			for status, response := range operation.(map[string]any)["responses"].(map[string]any) {
				media := map[string]*jsonschema.Schema{}
				if content, ok := response.(map[string]any)["content"].(map[string]any); ok {
					for name := range content {
						ref := fmt.Sprintf("%s#/paths/%s/%s/responses/%s/content/%s/schema", base, escape(path), method, status, escape(name))
						schema, err := compiler.Compile(ref)
						if err != nil {
							return nil, err
						}
						media[name] = schema
					}
				}
				route.responses[status] = media
			}
			routes = append(routes, route)
		}
	}
	// Static endpoints precede equally deep ID routes, as they do in the router.
	sort.Slice(routes, func(i, j int) bool {
		a, b := strings.Count(routes[i].path, "{"), strings.Count(routes[j].path, "{")
		if a != b {
			return a < b
		}
		return routes[i].path < routes[j].path
	})
	return routes, nil
})

func checkProductWireResponse(method, requestPath string, response productResponse) error {
	u, err := url.ParseRequestURI(requestPath)
	if err != nil {
		return err
	}
	if !strings.HasPrefix(u.Path, "/api/v1/") {
		return nil
	}
	routes, err := productWireContracts()
	if err != nil {
		return err
	}
	parts := strings.Split(strings.TrimPrefix(u.Path, "/api/v1"), "/")
	for _, route := range routes {
		if route.method != method {
			continue
		}
		template := strings.Split(route.path, "/")
		if len(parts) != len(template) {
			continue
		}
		matches := true
		for i, part := range template {
			if !strings.HasPrefix(part, "{") && part != parts[i] {
				matches = false
				break
			}
		}
		if !matches {
			continue
		}
		media, ok := route.responses[fmt.Sprint(response.status)]
		if !ok {
			if response.status < 400 {
				return fmt.Errorf("undocumented success %s %s: %d", method, route.path, response.status)
			}
			media = route.responses["default"]
		}
		if len(media) == 0 {
			if len(response.body) != 0 {
				return fmt.Errorf("bodyless %d response contains data", response.status)
			}
			return nil
		}
		contentType, _, err := mime.ParseMediaType(response.header.Get("Content-Type"))
		if err != nil {
			return err
		}
		schema, ok := media[contentType]
		if !ok {
			return fmt.Errorf("undocumented response media type: %s", contentType)
		}
		if contentType != "application/json" {
			return nil
		}
		var value any
		if err := json.Unmarshal(response.body, &value); err != nil {
			return err
		}
		if err := schema.Validate(value); err != nil {
			return fmt.Errorf("%s %s response violates control API contract: %w", method, route.path, err)
		}
		return nil
	}
	return fmt.Errorf("product used an undocumented API route: %s %s", method, u.Path)
}
