package openapi

import (
	"encoding/base64"
	"encoding/xml"
	"strings"
	"testing"
)

func TestXMLSeedSchemaAttributesNamespacesAndArrays(t *testing.T) {
	spec := []byte(`openapi: 3.1.1
info: {title: XML seeds, version: "1"}
paths:
  /users:
    post:
      requestBody:
        content:
          application/xml:
            schema:
              type: object
              xml: {name: User, namespace: 'urn:ffuuzz:users', prefix: u}
              properties:
                id: {type: integer, default: 7, xml: {attribute: true}}
                name: {type: string, default: 'a<&"b', xml: {name: displayName}}
                tags:
                  type: array
                  xml: {wrapped: true, name: labels}
                  items: {type: string, default: one, xml: {name: label}}
                roles:
                  type: array
                  xml: {name: ignored}
                  items: {type: string, default: admin}
      responses: {'200': {description: ok}}
`)
	parsed, err := Parse(spec)
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := GenerateSeeds(parsed, spec, Options{})
	if err != nil {
		t.Fatal(err)
	}
	req := sessions[0].Entries[0].Request
	body, _ := base64.StdEncoding.DecodeString(req.BodyB64)
	var user struct {
		XMLName xml.Name
		ID      string   `xml:"id,attr"`
		Name    string   `xml:"displayName"`
		Tags    []string `xml:"labels>label"`
		Roles   []string `xml:"roles"`
	}
	if err := xml.Unmarshal(body, &user); err != nil {
		t.Fatal(err)
	}
	if user.XMLName.Space != "urn:ffuuzz:users" || user.XMLName.Local != "User" || user.ID != "7" || user.Name != "a<&\"b" || len(user.Tags) != 1 || len(user.Roles) != 1 {
		t.Fatalf("wrong XML wire representation: %s (%+v)", body, user)
	}
	if len(req.SchemaHints) != 0 || strings.Contains(string(body), "ignored") {
		t.Fatal("XML must not carry JSON pointers or honor an unwrapped array name")
	}
}

func TestXMLLiteralExampleRetainsWireAndRejectsUnsafeDocuments(t *testing.T) {
	for _, example := range []string{`<user id="1"><name>a&amp;b</name></user>`, `<!DOCTYPE user SYSTEM "file:///etc/passwd"><user/>`, `<first/><second/>`, `<bad>`, strings.Repeat("<a>", 70) + strings.Repeat("</a>", 70)} {
		wire := strings.ReplaceAll(example, "'", "''")
		spec := []byte("openapi: 3.0.3\ninfo: {title: XML, version: '1'}\npaths:\n  /x:\n    post:\n      requestBody:\n        content:\n          application/xml:\n            schema: {type: object}\n            example: '" + wire + "'\n      responses: {'200': {description: ok}}\n")
		parsed, err := Parse(spec)
		if err != nil {
			t.Fatal(err)
		}
		sessions, err := GenerateSeeds(parsed, spec, Options{})
		if strings.HasPrefix(example, "<user") {
			if err != nil {
				t.Fatal(err)
			}
			body, _ := base64.StdEncoding.DecodeString(sessions[0].Entries[0].Request.BodyB64)
			if string(body) != example {
				t.Fatal("literal example changed")
			}
		} else if err == nil {
			t.Fatal("invalid or unsafe XML example accepted")
		}
	}
}
