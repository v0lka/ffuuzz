package roles

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNativeFuzzerBackgroundRefsPreserveCanonicalV1(t *testing.T) {
	old := string(encodeContract(t, contractResult(t, "fuzzer")))
	wire := strings.Replace(old, `"operation_refs"`, `"background_operation_refs"`, 1)
	parsed, err := ParseNativeResult("fuzzer", wire)
	if err != nil {
		t.Fatal(err)
	}
	want, _ := ParseResult("fuzzer", old)
	var a, b any
	_ = json.Unmarshal(parsed.Data, &a)
	_ = json.Unmarshal(want.Data, &b)
	first, _ := json.Marshal(a)
	second, _ := json.Marshal(b)
	if string(first) != string(second) {
		t.Fatal("native alias changed an identity or stored field")
	}
	if _, err := ParseResult("fuzzer", old); err != nil {
		t.Fatal("legacy result contract changed")
	}
	for _, bad := range []string{old, strings.Replace(wire, `"background_operation_refs":`, `"operation_refs":[],"background_operation_refs":`, 1), strings.Replace(wire, `"background_operation_refs":`, `"background_operation_refs":[],"background_operation_refs":`, 1)} {
		if _, err := ParseNativeResult("fuzzer", bad); err == nil {
			t.Fatal("ambiguous or duplicate native identity field accepted")
		}
	}
}
