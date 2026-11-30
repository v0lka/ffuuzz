package config

import (
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/joho/godotenv"
)

var singleQuotedEnv = regexp.MustCompile(`(?m)^\s*(?:export\s+)?[A-Za-z_][A-Za-z0-9_.]*\s*[=:]\s*'(?:\\.|[^'])*'`)
var doubleQuotedEnv = regexp.MustCompile(`(?m)^\s*(?:export\s+)?[A-Za-z_][A-Za-z0-9_.]*\s*[=:]\s*"(?:\\.|[^"\\])*"`)

// ParseDotEnv uses nil lookup to read references literally for the settings UI.
// Escaped and single-quoted dollars remain literal at startup. Process values
// are restored after parsing so their contents cannot alter the file syntax.
func ParseDotEnv(data []byte, lookup func(string) (string, bool)) (map[string]string, error) {
	text := string(data)
	marker := "__FFUUZZ_DOTENV_LITERAL__"
	for strings.Contains(text, marker) {
		marker += "_"
	}
	literal, escaped := marker+"D", marker+"E"
	replacements := []string{literal, "$", escaped, "$", marker + "B", `\`, marker + "Q", `"`}
	text = singleQuotedEnv.ReplaceAllStringFunc(text, func(value string) string {
		return strings.ReplaceAll(value, "$", literal)
	})
	// Shield quoted escapes from godotenv's quote-terminator handling, including
	// a literal backslash or quote immediately before the closing quote.
	text = doubleQuotedEnv.ReplaceAllStringFunc(text, func(value string) string {
		return strings.NewReplacer(`\\`, marker+"B", `\"`, marker+"Q", `\$`, escaped).Replace(value)
	})
	text = strings.ReplaceAll(text, `\$`, escaped)
	if lookup == nil {
		text = strings.ReplaceAll(text, "$", literal)
	} else {
		text = os.Expand(text, func(name string) string {
			if value, ok := lookup(name); ok {
				key := marker + "V" + strconv.Itoa(len(replacements)) + "_"
				replacements = append(replacements, key, value)
				return key
			}
			return "${" + name + "}"
		})
	}
	values, err := godotenv.Parse(strings.NewReader(text))
	if err != nil {
		return nil, err
	}
	restore := strings.NewReplacer(replacements...)
	for key, value := range values {
		values[key] = restore.Replace(value)
	}
	return values, nil
}
