package config

import "testing"

func TestArtifactPipelineConfiguration(t *testing.T) {
	c := DefaultConfig().ArtifactPipeline
	if c.Enabled || c.Files != 16 || c.Bytes != 16<<20 {
		t.Fatal(c)
	}
	for _, tc := range []struct {
		key, value string
		valid      bool
	}{
		{"FFUUZZ_ASYNC_ARTIFACTS", "false", true}, {"FFUUZZ_ASYNC_ARTIFACTS", "true", true}, {"FFUUZZ_ASYNC_ARTIFACTS", "", false}, {"FFUUZZ_ASYNC_ARTIFACTS", "maybe", false},
		{"FFUUZZ_ARTIFACT_QUEUE_FILES", "1", true}, {"FFUUZZ_ARTIFACT_QUEUE_FILES", "1024", true}, {"FFUUZZ_ARTIFACT_QUEUE_FILES", "0", false}, {"FFUUZZ_ARTIFACT_QUEUE_FILES", "1025", false}, {"FFUUZZ_ARTIFACT_QUEUE_FILES", "many", false},
		{"FFUUZZ_ARTIFACT_QUEUE_BYTES", "16777216", true}, {"FFUUZZ_ARTIFACT_QUEUE_BYTES", "1073741824", true}, {"FFUUZZ_ARTIFACT_QUEUE_BYTES", "16777215", false}, {"FFUUZZ_ARTIFACT_QUEUE_BYTES", "1073741825", false}, {"FFUUZZ_ARTIFACT_QUEUE_BYTES", "unlimited", false},
	} {
		t.Run(tc.key+tc.value, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			_, err := Load(nil)
			if (err == nil) != tc.valid {
				t.Fatal(tc, err)
			}
		})
	}
	t.Setenv("FFUUZZ_ASYNC_ARTIFACTS", "false")
	cfg, err := Load(nil)
	if err != nil || cfg.ArtifactPipeline.Enabled {
		t.Fatal(cfg.ArtifactPipeline, err)
	}
	t.Setenv("FFUUZZ_ASYNC_ARTIFACTS", "true")
	cfg, err = Load(nil)
	if err != nil || !cfg.ArtifactPipeline.Enabled {
		t.Fatal(cfg.ArtifactPipeline, err)
	}
}
