package config

import (
	"fmt"
	"os"
	"strconv"
)

func (c *Config) loadStorage() error {
	for _, v := range []struct {
		name string
		dst  *int64
	}{
		{"FFUUZZ_DB_STORAGE_BYTES", &c.Storage.DatabaseBytes}, {"FFUUZZ_DB_STORAGE_ROWS", &c.Storage.DatabaseRows},
		{"FFUUZZ_ARTIFACT_BYTES", &c.Storage.ArtifactBytes}, {"FFUUZZ_CORPUS_BYTES", &c.Storage.CorpusBytes},
		{"FFUUZZ_CORPUS_CACHE_BYTES", &c.Storage.CorpusCacheBytes},
	} {
		if raw, ok := os.LookupEnv(v.name); ok {
			n, err := strconv.ParseInt(raw, 10, 64)
			if err != nil {
				return fmt.Errorf("invalid %s", v.name)
			}
			*v.dst = n
		}
	}
	for _, v := range []struct {
		name string
		dst  *int
	}{
		{"FFUUZZ_ARTIFACT_FILES", &c.Storage.ArtifactFiles}, {"FFUUZZ_CORPUS_EXCHANGES", &c.Storage.CorpusExchanges},
	} {
		if raw, ok := os.LookupEnv(v.name); ok {
			n, err := strconv.Atoi(raw)
			if err != nil {
				return fmt.Errorf("invalid %s", v.name)
			}
			*v.dst = n
		}
	}
	c.ProxyToken = os.Getenv("FFUUZZ_PROXY_TOKEN")
	if err := c.Storage.Validate(); err != nil {
		return err
	}
	return validateAPIToken(c.ProxyToken)
}

// Proxy credentials are independent of REST and MCP credentials.
func ValidateProxyAccess(address, token string) error {
	if err := ValidateAPIAccess(address, token, nil); err != nil {
		return fmt.Errorf("unsafe proxy address/token: %w", err)
	}
	return nil
}
