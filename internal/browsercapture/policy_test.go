package browsercapture

import (
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"testing"

	"ffuuzz/internal/model"
)

func captureConfig(id string) model.BrowserCaptureConfig {
	return model.BrowserCaptureConfig{ID: id, TargetURL: "https://target.test/api/a%2Fb?x=1&x=2"}
}

const captureID = "314fbab3-9a29-4d84-a51c-fb493870e211"
const secondCaptureID = "0c060d36-1e72-453b-954e-a7d8535cc3a6"

func TestNormalizePreservesWireURLAndSixteenAuxiliaryOrigins(t *testing.T) {
	input := captureConfig(captureID)
	for i := range 16 {
		input.AllowedOrigins = append(input.AllowedOrigins, fmt.Sprintf("https://aux%d.test", i))
	}
	normalized, err := Normalize(input)
	if err != nil {
		t.Fatal(err)
	}
	if normalized.TargetURL != input.TargetURL || len(normalized.AllowedOrigins) != 17 || !slices.Contains(normalized.AllowedOrigins, "https://target.test:443") {
		t.Fatalf("wire URL or origin boundary changed: %+v", normalized)
	}
	again, err := Normalize(normalized)
	if err != nil || !reflect.DeepEqual(normalized, again) {
		t.Fatalf("normalized config was not idempotent: %+v, %v", again, err)
	}
	input.AllowedOrigins = append(input.AllowedOrigins, "https://excess.test")
	if _, err := Normalize(input); err == nil {
		t.Fatal("accepted seventeen auxiliary origins")
	}
}

func TestNormalizeCanonicalizesOnlyExplicitOrigins(t *testing.T) {
	cfg := captureConfig(captureID)
	cfg.AllowedOrigins = []string{"https://TARGET.test:443/", "http://aux.test", "http://aux.test:80", "https://target.test:8443"}
	got, err := Normalize(cfg)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"http://aux.test:80", "https://target.test:443", "https://target.test:8443"}
	if !reflect.DeepEqual(got.AllowedOrigins, want) {
		t.Fatalf("unexpected grants: %v", got.AllowedOrigins)
	}
	for _, forbidden := range []string{"https://www.target.test:443", "https://sub.target.test:443", "http://target.test:80", "https://aux.test:443"} {
		if slices.Contains(got.AllowedOrigins, forbidden) {
			t.Fatal("origin was automatically granted", forbidden)
		}
	}
}

func TestOriginRejectsAmbiguousAuthorities(t *testing.T) {
	for _, raw := range []string{
		"file:///private/file", "https:target.test/api", "https://user:secret@target.test/", "https://target.test./", "https://target_test/",
		"https://-target.test/", "https://target-.test/", "https://target..test/", "https://target.test:0/", "https://target.test:65536/",
		"https://target.test:/", "https://[fe80::1%25en0]/", "https://target.test\\other/",
	} {
		t.Run(raw, func(t *testing.T) {
			u, parseErr := url.Parse(raw)
			if parseErr == nil {
				if _, err := Origin(u); err == nil {
					t.Fatal("accepted ambiguous origin")
				}
			}
		})
	}
	for raw, want := range map[string]string{
		"http://TARGET.test/api": "http://target.test:80", "https://target.test:8443/": "https://target.test:8443", "https://[::1]/": "https://[::1]:443",
	} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if got, err := Origin(u); err != nil || got != want {
			t.Fatalf("%s: origin=%q error=%v", raw, got, err)
		}
	}
}

func TestNormalizeRejectsInvalidTargetAndOriginGrants(t *testing.T) {
	for _, raw := range []string{"https://target.test/path", "https://target.test?", "https://target.test#", "https://user:secret@target.test", "https://target.test:0", "https://*.target.test"} {
		cfg := captureConfig(captureID)
		cfg.AllowedOrigins = []string{raw}
		if _, err := Normalize(cfg); err == nil {
			t.Fatal("accepted non-origin grant", raw)
		}
	}
	for _, raw := range []string{"", "file:///tmp/file", "https://user:secret@target.test", "https://target.test:65536"} {
		cfg := captureConfig(captureID)
		cfg.TargetURL = raw
		if _, err := Normalize(cfg); err == nil {
			t.Fatal("accepted invalid target", raw)
		}
	}
}
