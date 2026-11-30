package config

import (
	"os"
	"strings"
)

var listenerEnvironmentKeys = [...]string{
	"FFUUZZ_API_TOKEN", "FFUUZZ_PROXY_TOKEN", "FFUUZZ_API_ORIGINS",
	"FFUUZZ_API_TLS_CERT", "FFUUZZ_API_TLS_KEY",
}

func applyListenerSettings(cfg *Config, lookup func(string) (string, bool)) {
	cfg.APIToken, _ = lookup("FFUUZZ_API_TOKEN")
	cfg.ProxyToken, _ = lookup("FFUUZZ_PROXY_TOKEN")
	cfg.APITLSCert, _ = lookup("FFUUZZ_API_TLS_CERT")
	cfg.APITLSKey, _ = lookup("FFUUZZ_API_TLS_KEY")
	if origins, _ := lookup("FFUUZZ_API_ORIGINS"); origins != "" {
		for _, origin := range strings.Split(origins, ",") {
			cfg.APIOrigins = append(cfg.APIOrigins, strings.TrimSpace(origin))
		}
	}
}

// ParseSavedSettings includes private listener settings without loading files or
// changing the process environment. It validates the edited addresses themselves;
// unchanged startup overrides still supply credentials and TLS configuration.
// A runtime-owned listener retains its trusted startup policy instead.
func ParseSavedSettings(values map[string]string, startup *Config) (*Config, []FieldError) {
	cfg, errs := ParseSettings(values)
	lookup := func(key string) (string, bool) {
		if startup != nil && startup.listenerOverrides != nil {
			if value, present := startup.listenerOverrides[key]; present {
				return value, true
			}
		} else if value, present := os.LookupEnv(key); present {
			return value, true
		}
		value, present := values[key]
		return value, present
	}
	applyListenerSettings(cfg, lookup)
	if startup != nil && startup.SettingOrigins["api_address"].Source == SettingRuntime {
		// The native host owns this listener on every start, independently of
		// external-server values retained in the profile or environment.
		cfg.APIAddress, cfg.APIToken = startup.APIAddress, startup.APIToken
		cfg.APIOrigins = append([]string(nil), startup.APIOrigins...)
		cfg.APITLSCert, cfg.APITLSKey = startup.APITLSCert, startup.APITLSKey
	}
	return cfg, errs
}
