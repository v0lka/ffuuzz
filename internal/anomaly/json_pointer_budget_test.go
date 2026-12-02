package anomaly

import (
	"encoding/base64"
	"ffuuzz/internal/model"
	"strings"
	"testing"
)

// Locator construction must account for all copied prefixes before allocation.
func TestInputValuesJSONPointerStorageBudget(t *testing.T) {
	for name, body := range map[string]string{
		"long_key":    `{"` + strings.Repeat("k", 4096) + `":"x"}`,
		"escaped_key": `{"` + strings.Repeat("/", 2048) + `":"x"}`,
		"aggregate":   `{"` + strings.Repeat("k", 2000) + `":[` + strings.Repeat(`"x",`, 2999) + `"x"]}`,
	} {
		t.Run(name, func(t *testing.T) {
			inputs := inputValues(model.RequestData{BodyB64: base64.StdEncoding.EncodeToString([]byte(body))})
			if inputs.bounded || inputs.bodyComparable {
				t.Fatal("expanded pointers were accepted")
			}
			bytes := 0
			for locator := range inputs.values {
				if locator.surface == "json" {
					bytes += len(locator.key)
					if len(locator.key) > 4096 {
						t.Fatal("oversize locator retained")
					}
				}
			}
			if bytes > 4<<20 {
				t.Fatal("aggregate locator budget exceeded")
			}
		})
	}
	body := `{"a/b":{"~key":["x"]}}`
	inputs := inputValues(model.RequestData{BodyB64: base64.StdEncoding.EncodeToString([]byte(body))})
	if !inputs.bounded || !inputs.bodyComparable || inputs.values[inputLocator{"json", "/a~1b/~0key/0", 0}] != "x" {
		t.Fatal("normal escaped locator changed")
	}
}
