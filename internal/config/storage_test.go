package config

import "testing"

func TestCorpusCacheSettings(t *testing.T) {
	if DefaultConfig().Storage.CorpusCacheBytes != 8<<20 {
		t.Fatal("unexpected cache default")
	}
	for _, value := range []string{"1", "8388608", "1073741824", "0", "-1", "1073741825", "unlimited", ""} {
		t.Run(value, func(t *testing.T) {
			t.Setenv("FFUUZZ_CORPUS_CACHE_BYTES", value)
			cfg, err := Load(nil)
			valid := value == "1" || value == "8388608" || value == "1073741824"
			if (err == nil) != valid {
				t.Fatal("invalid cache configuration accepted", value, err)
			}
			if valid && cfg.Storage.CorpusCacheBytes < 1 {
				t.Fatal(cfg.Storage)
			}
		})
	}
}
