package triage

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
	"testing"
)

// Adjacent identifiers share separators but must all normalize on the first pass.
func TestNormalizePathAdjacentIDsAndIdempotence(t *testing.T) {
	uuid := "550e8400-e29b-41d4-a716-446655440000"
	for _, tc := range []struct{ path, want string }{
		{"/1/2/3/", "/{id}/{id}/{id}/"},
		{"/" + uuid + "/" + uuid, "/{uuid}/{uuid}"},
		{"//1//2/" + uuid + "/" + strings.Repeat("x", 64), "//{id}//{id}/{uuid}/{fuzz}"},
		{"/v2/12abc/%31/../x", "/v2/12abc/%31/../x"},
	} {
		if got := NormalizePath(tc.path); got != tc.want || NormalizePath(got) != got {
			t.Errorf("unstable normalization: %q -> %q -> %q; want %q", tc.path, got, NormalizePath(got), tc.want)
		}
	}
}

// Removing recursive reconstruction must preserve exact hashes and array/value identity.
func TestPayloadHashCanonicalJSONAndRawFallback(t *testing.T) {
	canonical := `{"a":[{"a":null,"b":9007199254740993},[],true,"text"],"z":1}`
	otherOrder := ` { "z": 1, "a": [ {"b":9007199254740993,"a":null}, [], true, "text"] } `
	for _, tc := range []struct{ input, hashed string }{
		{canonical, canonical}, {otherOrder, canonical},
		{`null`, `null`}, {`[]`, `[]`}, {`[2,1]`, `[2,1]`},
		{`{"x":1} trailing`, `{"x":1} trailing`},
	} {
		sum := sha256.Sum256([]byte(tc.hashed))
		if got := HashPayload(base64.StdEncoding.EncodeToString([]byte(tc.input))); got != hex.EncodeToString(sum[:8]) {
			t.Errorf("hash changed for %q: %s", tc.input, got)
		}
	}
	for _, other := range []string{strings.Replace(canonical, "9007199254740993", "9007199254740992", 1), `[1,2]`, `{}`, `null`} {
		if HashPayload(base64.StdEncoding.EncodeToString([]byte(canonical))) == HashPayload(base64.StdEncoding.EncodeToString([]byte(other))) {
			t.Error("distinct JSON values were collapsed")
		}
	}
}

func FuzzNormalizePathIdempotence(f *testing.F) {
	for _, path := range []string{"/1/2/3", "/x//42/43/", "/a%2Fb", "", "/" + strings.Repeat("a", 64)} {
		f.Add(path)
	}
	f.Fuzz(func(t *testing.T, path string) {
		once := NormalizePath(path)
		if twice := NormalizePath(once); twice != once {
			t.Fatalf("normalization changed on repeat: %q -> %q -> %q", path, once, twice)
		}
	})
}
