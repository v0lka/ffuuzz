package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joho/godotenv"
)

func TestDotEnvLiteralValuesAndReferenceExpansion(t *testing.T) {
	t.Setenv("FFUUZZ_DOTENV_PROCESS", "private \"quote\" # literal\n$INNER")
	data := []byte("LOCAL=hello\nEXPANDED=${FFUUZZ_DOTENV_PROCESS}\nFROM_LOCAL=${LOCAL}_world\nLITERAL='$FFUUZZ_DOTENV_PROCESS'\nESCAPED=\"\\$FFUUZZ_DOTENV_PROCESS\"\n")
	values, err := ParseDotEnv(data, os.LookupEnv)
	if err != nil {
		t.Fatal(err)
	}
	if values["EXPANDED"] != os.Getenv("FFUUZZ_DOTENV_PROCESS") || values["FROM_LOCAL"] != "hello_world" ||
		values["LITERAL"] != "$FFUUZZ_DOTENV_PROCESS" || values["ESCAPED"] != "$FFUUZZ_DOTENV_PROCESS" {
		t.Fatal(values)
	}
	literal, err := ParseDotEnv(data, nil)
	if err != nil || literal["EXPANDED"] != "${FFUUZZ_DOTENV_PROCESS}" || literal["FROM_LOCAL"] != "${LOCAL}_world" {
		t.Fatal(literal, err)
	}
}

func TestStartupKeepsEscapedLiteralDollars(t *testing.T) {
	t.Setenv("FFUUZZ_DOTENV_SOURCE", "unwanted expansion")
	key := "FFUUZZ_DOTENV_SAVED"
	old, exists := os.LookupEnv(key)
	_ = os.Unsetenv(key)
	t.Cleanup(func() {
		if exists {
			_ = os.Setenv(key, old)
		} else {
			_ = os.Unsetenv(key)
		}
	})
	want := "value # '$FFUUZZ_DOTENV_SOURCE' \\ \"quoted\""
	line, err := godotenv.Marshal(map[string]string{key: want})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte(line+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := loadDotEnv(path); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv(key); got != want || strings.Contains(got, "unwanted expansion") {
		t.Fatalf("startup value=%q want=%q", got, want)
	}
}

func TestDotEnvManyProcessReferencesStayDistinct(t *testing.T) {
	var data strings.Builder
	const count = 100
	for i := 0; i < count; i++ {
		fmt.Fprintf(&data, "KEY%d=${SOURCE%d}\n", i, i)
	}
	values, err := ParseDotEnv([]byte(data.String()), func(name string) (string, bool) { return "value:" + name, true })
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < count; i++ {
		if got, want := values[fmt.Sprintf("KEY%d", i)], fmt.Sprintf("value:SOURCE%d", i); got != want {
			t.Fatalf("%d: %q want %q", i, got, want)
		}
	}
}
