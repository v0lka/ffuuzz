package engine

import (
	"encoding/base64"
	"math/rand"
	"strings"
	"testing"
)

// Compare against the previous full decode, including malformed imported data.
func TestMutationBodyPreviewEquivalence(t *testing.T) {
	check := func(encoded string) {
		t.Helper()
		decoded, _ := base64.StdEncoding.DecodeString(encoded)
		want := truncString(string(decoded), 80)
		if got := mutationBodyPreview(encoded); got != want {
			t.Fatalf("preview mismatch for %d encoded bytes: got %q, want %q", len(encoded), got, want)
		}
	}
	for _, size := range []int{0, 1, 2, 3, 79, 80, 81, 82, 4096, 8 << 20} {
		body := make([]byte, size)
		rand.New(rand.NewSource(int64(size))).Read(body)
		encoded := base64.StdEncoding.EncodeToString(body)
		check(encoded)
		check("\r\n" + encoded + "\n!")
		if len(encoded) > 108 {
			check(encoded[:104] + "\r\n" + encoded[104:])
		}
	}
	for _, encoded := range []string{"Zg==", "Zh==", "Zm8=", "Zm9=", "AA=", "AAA", "AA!A", "\r\n", strings.Repeat("\n", 200) + "Zg=="} {
		check(encoded)
	}
	// Exercise partial groups and corruption on either side of the prefix limit.
	rng := rand.New(rand.NewSource(42))
	for i := 0; i < 5000; i++ {
		body := make([]byte, rng.Intn(256))
		rng.Read(body)
		encoded := base64.StdEncoding.EncodeToString(body)
		if len(encoded) > 0 {
			pos := rng.Intn(len(encoded))
			if i%2 == 0 {
				encoded = encoded[:pos] + "!" + encoded[pos+1:]
			} else {
				encoded = encoded[:pos] + "\r\n" + encoded[pos:]
			}
		}
		check(encoded)
	}
}

// Keep byte-to-preview costs visible separately from HTTP and filesystem costs.
func BenchmarkMutationBodyPreview(b *testing.B) {
	encoded := base64.StdEncoding.EncodeToString([]byte(strings.Repeat("payload ", 8192)))
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_ = mutationBodyPreview(encoded)
	}
}

func FuzzMutationBodyPreviewEquivalence(f *testing.F) {
	f.Add("Zg==")
	f.Add("Zm9=\r\n")
	f.Add(strings.Repeat("YWJj", 30) + "!")
	f.Fuzz(func(t *testing.T, encoded string) {
		if len(encoded) > 8192 {
			t.Skip()
		}
		decoded, _ := base64.StdEncoding.DecodeString(encoded)
		if mutationBodyPreview(encoded) != truncString(string(decoded), 80) {
			t.Fatal("preview differs from full decode")
		}
	})
}
