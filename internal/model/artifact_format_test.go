package model

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

// Include values that a browser cannot represent as a JavaScript number.
func TestArtifactFormatSeedPrecisionAndCompatibility(t *testing.T) {
	for _, seed := range []int64{0, 9007199254740993, math.MaxInt64, math.MinInt64} {
		data, err := json.Marshal(ArtifactPayload{MutationSeed: seed})
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(data), `"schema_version":2`) || !strings.Contains(string(data), `"mutation_seed":"`) {
			t.Fatal("noncanonical artifact", string(data))
		}
		var p ArtifactPayload
		if err = json.Unmarshal(data, &p); err != nil || p.MutationSeed != seed {
			t.Fatal("seed changed", err)
		}
	}
	for _, data := range []string{`{"mutation_seed":9007199254740993}`, `{"schema_version":1,"mutation_seed":9007199254740993}`} {
		var p ArtifactPayload
		if err := json.Unmarshal([]byte(data), &p); err != nil || p.MutationSeed != 9007199254740993 {
			t.Fatal("legacy artifact rejected", err)
		}
	}
	for _, data := range []string{`{"schema_version":3}`, `{"schema_version":-1}`, `{"mutation_seed":null}`, `{"mutation_seed":1.5}`, `{"schema_version":2,"mutation_seed":42}`, `{"mutation_seed":"9223372036854775808"}`} {
		var p ArtifactPayload
		if json.Unmarshal([]byte(data), &p) == nil {
			t.Fatal("invalid artifact accepted", data)
		}
	}
}
