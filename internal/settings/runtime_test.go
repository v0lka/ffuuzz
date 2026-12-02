package settings

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ffuuzz/internal/config"
	"github.com/lib/pq"
)

// Saved edits and caller mutations cannot rewrite a startup observation.
func TestRuntimeSettingsRemainPrivateAndImmutable(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.Workers = 13
	cfg.DatabaseURI = "postgres://user:PRIVATE_PASSWORD@localhost/db"
	cfg.LLM.APIKey = "PRIVATE_KEY"
	cfg.ArtifactDir = "/tmp/PRIVATE_KEY"
	cfg.LLM.Model = "PRIVATE_PASSWORD"
	cfg.SettingOrigins = map[string]config.SettingOrigin{"workers": {Source: config.SettingEnvironment}}
	service := New(filepath.Join(t.TempDir(), ".env"), cfg)
	cfg.Workers = 99
	cfg.SettingOrigins["workers"] = config.SettingOrigin{Source: config.SettingFile}
	workers := 7
	if err := service.Save(context.Background(), Update{Workers: &workers}); err != nil {
		t.Fatal(err)
	}
	view, err := service.Runtime(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !view.Fields["artifact_dir"].Redacted || !view.Fields["llm.model"].Redacted {
		t.Fatal("expanded credentials were not hidden")
	}
	if field := view.Fields["workers"]; field.Effective != "13" || field.Source != config.SettingEnvironment {
		t.Fatal(field)
	}
	encoded, _ := json.Marshal(view)
	if strings.Contains(string(encoded), "PRIVATE_") {
		t.Fatal("runtime metadata disclosed credentials")
	}
	view.Fields["workers"] = RuntimeField{Effective: "changed"}
	again, err := service.Runtime(context.Background())
	if err != nil || again.Fields["workers"].Effective != "13" {
		t.Fatal(again, err)
	}
	saved, err := service.Read(context.Background())
	if err != nil || saved.Workers != 7 {
		t.Fatal(saved, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := service.Read(ctx); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := service.Save(ctx, Update{Workers: &workers}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// Driver-decoded secrets remain private after dotenv copies them into public fields.
func TestRuntimeSettingsRedactDatabaseCredentialFormats(t *testing.T) {
	for _, test := range []struct {
		name, dsn, password, environment string
	}{
		{"URI", "postgres://review:SYNTHETIC_PASSWORD@localhost/review?sslmode=disable", "SYNTHETIC_PASSWORD", ""},
		{"quoted keyword", "host=localhost dbname=review password='SYNTHETIC_PASSWORD' sslmode=disable", "SYNTHETIC_PASSWORD", ""},
		{"escaped keyword", `host=localhost dbname=review password='SYNTHETIC quoted\'\\pass' sslmode=disable`, `SYNTHETIC quoted'\pass`, ""},
		{"environment", "postgres://review@localhost/review?sslmode=disable", "SYNTHETIC_PASSWORD", "SYNTHETIC_PASSWORD"},
		{"TLS password", "postgres://review@localhost/review?sslmode=disable&sslpassword=SYNTHETIC_TLS_PASSWORD", "SYNTHETIC_TLS_PASSWORD", ""},
	} {
		for _, replica := range []bool{false, true} {
			name := test.name + "/primary"
			if replica {
				name = test.name + "/replica"
			}
			t.Run(name, func(t *testing.T) {
				t.Chdir(t.TempDir())
				t.Setenv("PGPASSWORD", test.environment)
				t.Setenv("PGSERVICE", "")
				t.Setenv("PGSERVICEFILE", "")
				t.Setenv("PGPASSFILE", "")
				t.Setenv("FFUUZZ_DATABASE_URI", test.dsn)
				t.Setenv("FFUUZZ_DB_READ_REPLICA_URI", "")
				if replica {
					t.Setenv("FFUUZZ_DATABASE_URI", "postgres://review@localhost/primary?sslmode=disable")
					t.Setenv("FFUUZZ_DB_READ_REPLICA_URI", test.dsn)
				}
				t.Setenv("FFUUZZ_LLM_ENABLED", "false")
				t.Setenv("FFUUZZ_REVIEW_SECRET", test.password)
				t.Setenv("FFUUZZ_ARTIFACT_DIR", "")
				if err := os.Unsetenv("FFUUZZ_ARTIFACT_DIR"); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(".env", []byte("FFUUZZ_ARTIFACT_DIR=/private/tmp/${FFUUZZ_REVIEW_SECRET}/artifacts\n"), 0600); err != nil {
					t.Fatal(err)
				}
				active, err := config.Load(nil)
				if err != nil {
					t.Fatal("configuration was rejected")
				}
				database, err := pq.NewConfig(test.dsn)
				if err != nil || database.Password != test.password && database.Runtime["sslpassword"] != test.password {
					t.Fatal("driver did not recover the fixture credential")
				}
				view, err := New("unused", active).Runtime(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				field := view.Fields["artifact_dir"]
				if !field.Redacted || field.Effective != MaskedAPIKey {
					t.Fatal("expanded credential was not redacted")
				}
				encoded, err := json.Marshal(view)
				if err != nil || strings.Contains(string(encoded), test.password) {
					t.Fatal("public runtime JSON contains the fixture credential")
				}
			})
		}
	}
}
