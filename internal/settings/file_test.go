package settings

import (
	"encoding/json"
	"math/rand"
	"reflect"
	"testing"

	"ffuuzz/internal/config"
)

func TestConfigEmptyNestedObjectsDoNotWrite(t *testing.T) {
	var request Update
	if err := json.Unmarshal([]byte(`{"llm":{},"tls":{},"cert_cache":{}}`), &request); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(collectUpdates(request), map[string]string{}) {
		t.Fatal(collectUpdates(request))
	}
}

func TestConfigLiteralAssignmentsRoundTripSpecialCharacterCombinations(t *testing.T) {
	rng := rand.New(rand.NewSource(83))
	alphabet := []rune("ab01 '\"\\\t#${}Привет🌍")
	for sample := 0; sample < 500; sample++ {
		value := make([]rune, rng.Intn(40))
		for i := range value {
			value[i] = alphabet[rng.Intn(len(alphabet))]
		}
		want := string(value)
		line := formatEnvAssignment("FFUUZZ_TEST_LITERAL", want)
		for _, lookup := range []func(string) (string, bool){nil, func(string) (string, bool) { return "unexpected expansion", true }} {
			got, err := config.ParseDotEnv([]byte(line+"\n"), lookup)
			if err != nil || got["FFUUZZ_TEST_LITERAL"] != want {
				t.Fatalf("value=%q line=%q got=%q err=%v", want, line, got["FFUUZZ_TEST_LITERAL"], err)
			}
		}
	}
}
