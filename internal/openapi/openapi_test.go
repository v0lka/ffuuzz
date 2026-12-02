package openapi

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestParseAndGenerateOpenAPI3Seeds(t *testing.T) {
	spec := []byte(`openapi: 3.0.3
info:
  title: demo
  version: "1"
servers:
  - url: https://api.example.test/v1
paths:
  /users/{id}:
    get:
      parameters:
        - name: id
          in: path
          required: true
          schema: {type: integer, minimum: 1}
        - name: email
          in: query
          schema: {type: string, format: email}
          example: user@example.com
      responses:
        "200":
          description: ok
          content:
            application/json:
              schema:
                type: object
                properties:
                  id: {type: integer}
  /users:
    post:
      requestBody:
        required: true
        content:
          application/json:
            schema:
              type: object
              required: [age, email]
              properties:
                age: {type: integer, minimum: 0, maximum: 120}
                email: {type: string, format: email}
      responses:
        "201": {description: created}
`)
	parsed, err := Parse(spec)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.SourceVersion != "3.0.3" {
		t.Fatalf("unexpected version %q", parsed.SourceVersion)
	}
	sessions, err := GenerateSeeds(parsed, spec, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) == 0 {
		t.Fatal("expected seed sessions")
	}
	var gotGET, gotPOST bool
	for _, sess := range sessions {
		for _, ex := range sess.Entries {
			switch ex.Request.Method {
			case "GET":
				gotGET = true
				if !strings.Contains(ex.Request.Path, "/v1/users/1") || !strings.Contains(ex.Request.Query, "email=user%40example.com") {
					t.Fatalf("unexpected GET seed: path=%q query=%q", ex.Request.Path, ex.Request.Query)
				}
				if len(ex.Request.SchemaHints) < 2 {
					t.Fatalf("missing parameter hints: %+v", ex.Request.SchemaHints)
				}
			case "POST":
				gotPOST = true
				body, err := base64.StdEncoding.DecodeString(ex.Request.BodyB64)
				if err != nil || !strings.Contains(string(body), `"email":"user@example.com"`) {
					t.Fatalf("unexpected POST body %q err=%v", body, err)
				}
				if len(ex.Request.SchemaHints) < 2 {
					t.Fatalf("missing body hints: %+v", ex.Request.SchemaHints)
				}
			}
		}
	}
	if !gotGET || !gotPOST {
		t.Fatalf("expected GET and POST seeds, got GET=%v POST=%v", gotGET, gotPOST)
	}
}

// Фаза 3.2 (OpenAPI): проверяем обратную совместимость Swagger 2.0 через конвертацию в OpenAPI 3.x.
func TestParseSwagger2Compatibility(t *testing.T) {
	spec := []byte(`swagger: "2.0"
info:
  title: legacy
  version: "1"
host: legacy.example.test
basePath: /api
schemes: [https]
paths:
  /ping:
    get:
      responses:
        "200": {description: ok}
`)
	parsed, err := Parse(spec)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.SourceVersion != "2.0" {
		t.Fatalf("unexpected source version %q", parsed.SourceVersion)
	}
	sessions, err := GenerateSeeds(parsed, spec, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 1 || sessions[0].Target.Host != "legacy.example.test" {
		t.Fatalf("unexpected Swagger seed: %+v", sessions)
	}
}
