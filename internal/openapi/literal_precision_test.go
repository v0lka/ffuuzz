package openapi

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"testing"
)

// Original literal numbers must survive both schema versions and composition.
func TestRequestLiteralIntegerPrecision(t *testing.T) {
	for _, version := range []string{"3.0.3", "3.1.1"} {
		for _, keyword := range []string{"example", "default", "enum"} {
			for _, wrapper := range []string{"plain", "oneOf", "allOf"} {
				t.Run(version+"/"+keyword+"/"+wrapper, func(t *testing.T) {
					value := "9007199254740993"
					if keyword == "enum" {
						value = "[" + value + "]"
					}
					schema := fmt.Sprintf(`{"type":"object","properties":{"id":{"type":"integer","%s":%s}}}`, keyword, value)
					if wrapper != "plain" {
						schema = fmt.Sprintf(`{"type":"object","%s":[%s]}`, wrapper, schema)
					}
					data := []byte(fmt.Sprintf(`{"openapi":%q,"info":{"title":"precision","version":"1"},"servers":[{"url":"https://example.test"}],"paths":{"/item":{"post":{"requestBody":{"content":{"application/json":{"schema":%s}}},"responses":{"200":{"description":"ok"}}}}}}`, version, schema))
					rows, _, err := ImportContext(context.Background(), data, Options{})
					if err != nil {
						t.Fatal(err)
					}
					body, err := base64.StdEncoding.DecodeString(rows[0].Entries[0].Request.BodyB64)
					if err != nil || string(body) != `{"id":9007199254740993}` {
						t.Fatal("literal integer changed", string(body), err)
					}
				})
			}
		}
	}
}

// Relative server paths preserve encoded separators just like absolute overrides.
func TestRelativeServerEscapedPath(t *testing.T) {
	for _, path := range []string{"/v1%2Ftenant", "/v1%25tenant", "/caf%C3%A9", "/v1/a%3Fb%23c", "/v1//tenant"} {
		data := []byte(fmt.Sprintf(`{"openapi":"3.0.3","info":{"title":"path","version":"1"},"servers":[{"url":%q}],"paths":{"/ping":{"get":{"responses":{"200":{"description":"ok"}}}}}}`, path))
		rows, _, err := ImportContext(context.Background(), data, Options{})
		if err != nil {
			t.Fatal(path, err)
		}
		if got := rows[0].Entries[0].Request.Path; got != strings.TrimSuffix(path, "/")+"/ping" {
			t.Fatalf("relative server changed path: got=%s base=%s", got, path)
		}
	}
}
