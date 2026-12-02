package settings

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ffuuzz/internal/config"
)

// Saving a scalar must preserve unrelated logical values and every supported delimiter.
func TestSaveLogicalDotEnvAssignments(t *testing.T) {
	for _, input := range []string{
		"OTHER='prefix\nFFUUZZ_RPS=30\nsuffix'\nFFUUZZ_RPS=20\n",
		"OTHER=\"prefix\nFFUUZZ_RPS: 30\nsuffix\"\nexport FFUUZZ_RPS: 20\n",
		"# FFUUZZ_RPS=10\nFFUUZZ_RPS: 20\nexport FFUUZZ_RPS=30\n",
		"OTHER='line one\nline two'\r\nFFUUZZ_RPS: 20\r\n",
		"OTHER='old\nFFUUZZ_RPS=999\nkey'\nFFUUZZ_RPS=20",
	} {
		for _, want := range []int{50, 60} {
			t.Run(strings.Split(input, "\n")[0], func(t *testing.T) {
				path := filepath.Join(t.TempDir(), ".env")
				if err := os.WriteFile(path, []byte(input), 0600); err != nil {
					t.Fatal(err)
				}
				before, err := config.ParseDotEnv([]byte(input), nil)
				if err != nil {
					t.Fatal(err)
				}
				service := New(path, nil)
				if err := service.Save(context.Background(), Update{RPS: &want}); err != nil {
					t.Fatal(err)
				}
				data, _ := os.ReadFile(path)
				after, err := config.ParseDotEnv(data, nil)
				if err != nil {
					t.Fatal(err)
				}
				for key, value := range before {
					if key != "FFUUZZ_RPS" && after[key] != value {
						t.Fatalf("unrelated value changed: %s", key)
					}
				}
				view, err := service.Read(context.Background())
				if err != nil || view.RPS != want {
					t.Fatalf("requested %d; saved %v, %v", want, view, err)
				}
			})
		}
	}
}
