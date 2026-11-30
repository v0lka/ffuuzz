package mutate

import "testing"

func TestLLMPayloadNetworkDestinations(t *testing.T) {
	for _, value := range []string{"http://callback.attacker.org/a", "//callback.attacker.org", "name@callback.attacker.org", "http://attacker/a", "http://8.8.8.8/a", "http://[2001:4860:4860::8888]/", "http%3A%2F%2Fcallback.attacker.org", "http&#58;&#47;&#47;callback.attacker.org", "http://user:pass@safe.invalid"} {
		if llmPayloadNetworkSafe(value) {
			t.Errorf("public or ambiguous destination accepted: %q", value)
		}
	}
	for _, value := range []string{"' OR 1=1 --", "synthetic@example.invalid", "http://callback.invalid/a", "http://localhost:8080/", "http://127.0.0.1/", "http://[::1]/", "http://[::ffff:127.0.0.1]/", "http%3A%2F%2Ftest.invalid"} {
		if !llmPayloadNetworkSafe(value) {
			t.Errorf("synthetic/local value rejected: %q", value)
		}
	}
}
