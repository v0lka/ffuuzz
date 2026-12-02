package mutate

import (
	"bytes"
	"mime"
	"net/textproto"
	"strings"
	"testing"
)

func multipartFixture(t *testing.T) (string, string) {
	t.Helper()
	p := []multipartPart{{Header: textproto.MIMEHeader{"Content-Disposition": {`form-data; name="upload"; filename="photo.jpg"`}, "Content-Transfer-Encoding": {"quoted-printable"}}, Body: []byte("a=3Db")}, {Header: textproto.MIMEHeader{"Content-Disposition": {`form-data; name="caption"`}}, Body: []byte("caption")}}
	b, e := serializeMultipart(p, "fixtureBoundary")
	if e != nil {
		t.Fatal(e)
	}
	return "multipart/form-data; boundary=fixtureBoundary", string(b)
}
func TestMultipartProtocolOperators(t *testing.T) {
	ct, body := multipartFixture(t)
	for _, op := range allMultipartOps {
		t.Run(op, func(t *testing.T) {
			m := &MultipartMutator{MaxBodyLen: 4096, EnabledOps: []string{op}, AllowMalformed: true}
			ex := protocolExchange(ct, body)
			r := m.Mutate(ex, newRNG(3), 1)
			if len(r.Operators) != 1 {
				t.Fatalf("operator not applied: %s", op)
			}
			out := protocolBody(t, r.Exchange)
			_, params, e := mime.ParseMediaType(firstHeaderValue(r.Exchange.Request.Headers, "Content-Type"))
			if e != nil {
				t.Fatal(e)
			}
			parts, e := m.parseMultipart(out, params["boundary"])
			if op == "boundary_mismatch" {
				if e == nil {
					t.Fatal("boundary mismatch was repaired")
				}
			} else {
				if e != nil {
					t.Fatal(e)
				}
				if len(out) > 4096 {
					t.Fatal("budget")
				}
				if !bytes.Contains(out, []byte("--"+params["boundary"]+"--")) {
					t.Fatal("missing terminator")
				}
				if op == "filename_extension" && !strings.Contains(string(out), ".php.jpg") {
					t.Fatal("double extension missing")
				}
				if op == "filename_path" && !strings.Contains(string(out), "../../ffuuzz/") {
					t.Fatal("filename traversal missing")
				}
				if op == "content_disposition_injection" && !strings.Contains(string(out), "X-FFuuzz-Probe:") {
					t.Fatal("disposition probe missing")
				}
				if op == "boundary_rewrite" {
					if params["boundary"] == "fixtureBoundary" {
						t.Fatal("boundary unchanged")
					}
					if string(parts[0].Body) != "a=3Db" || parts[0].Header.Get("Content-Transfer-Encoding") != "quoted-printable" {
						t.Fatal("quoted-printable was normalized")
					}
				}
			}
			assertReproducible(t, m, ex)
		})
	}
}
