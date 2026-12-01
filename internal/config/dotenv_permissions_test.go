package config

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestDotEnvSecretPermissionsWarnWithoutChangingStartup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX permission bits are not Windows ACLs")
	}
	for _, tc := range []struct {
		name, content string
		mode          os.FileMode
		warn          bool
	}{
		{"public_token", "FFUUZZ_API_TOKEN=PRIVATE_TOKEN\nFFUUZZ_LLM_API_KEY=PRIVATE_KEY\n", 0644, true},
		{"group_connection", "FFUUZZ_DATABASE_URI=postgres://probe:PRIVATE_PASSWORD@localhost/probe\n", 0640, true},
		{"replica", "FFUUZZ_DB_READ_REPLICA_URI=postgres://probe:PRIVATE_PASSWORD@localhost/probe\n", 0644, true},
		{"compose_password", "DB_PASS=PRIVATE_PASSWORD\n", 0644, true},
		{"private_compose_password", "DB_PASS=PRIVATE_PASSWORD\n", 0600, false},
		{"private_key", "FFUUZZ_LLM_API_KEY=PRIVATE_KEY\n", 0600, false},
		{"empty_key", "FFUUZZ_LLM_API_KEY=\n", 0644, false},
		{"public_settings", "FFUUZZ_WORKERS=2\n", 0644, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, key := range []string{"FFUUZZ_API_TOKEN", "FFUUZZ_LLM_API_KEY", "FFUUZZ_DATABASE_URI", "FFUUZZ_DB_READ_REPLICA_URI", "FFUUZZ_WORKERS", "DB_PASS"} {
				t.Setenv(key, "inherited")
			}
			path := filepath.Join(t.TempDir(), ".env")
			if err := os.WriteFile(path, []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, tc.mode); err != nil {
				t.Fatal(err)
			}
			reader, writer, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = reader.Close() }()
			previous := os.Stderr
			os.Stderr = writer
			err = loadDotEnv(path)
			os.Stderr = previous
			_ = writer.Close()
			warning, readErr := io.ReadAll(reader)
			if err != nil || readErr != nil {
				t.Fatal(err, readErr)
			}
			if strings.Contains(string(warning), "chmod 600") != tc.warn || strings.Contains(string(warning), "PRIVATE_") || strings.Count(string(warning), "warn:") > 1 {
				t.Fatal("incorrect or unsafe warning", string(warning))
			}
			info, err := os.Stat(path)
			if err != nil || info.Mode().Perm() != tc.mode || os.Getenv("FFUUZZ_LLM_API_KEY") != "inherited" {
				t.Fatal("warning changed file rights or startup precedence", err)
			}
		})
	}
}
