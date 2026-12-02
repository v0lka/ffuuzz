package settings

import (
	"context"
	"crypto/hmac"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/joho/godotenv"

	"ffuuzz/internal/config"
)

// Validation failures carry only public field descriptions, never saved secret values.
type ValidationError struct{ Fields []config.FieldError }

func (*ValidationError) Error() string { return "saved configuration is invalid" }

// updateEnvFile reads the existing .env file, applies the requested updates
// by logical assignment (preserving comments and unrelated values), and writes it back.
func (s *Service) updateEnvFile(ctx context.Context, req Update) error {
	configFileMu.Lock()
	defer configFileMu.Unlock()
	path := s.path
	if err := ctx.Err(); err != nil {
		return err
	}
	// A user-selected .env symlink is supported; publish at its resolved target
	// so an atomic save does not replace the symlink itself.
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		resolved, err := filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}
		path = resolved
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	if info, err := os.Stat(path); err == nil && !info.Mode().IsRegular() {
		return fmt.Errorf("configuration must be a regular file")
	} else if err != nil && !os.IsNotExist(err) {
		return err
	}
	// Read existing file (empty if missing).
	var lines []string
	data, err := os.ReadFile(path)
	if err == nil {
		lines = splitEnvStatements(string(data))
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	// Compare under the publication lock, before applying even an empty patch.
	if req.ExpectedRevision != nil && !hmac.Equal([]byte(*req.ExpectedRevision), []byte(s.revision(data, err == nil))) {
		return ErrChanged
	}

	// Build a map of env keys to new string values (only for fields present in request).
	updates := collectUpdates(req)
	// Re-saving a literal preview must not disable an existing dotenv reference.
	saved, parseErr := config.ParseDotEnv(data, nil)
	if parseErr != nil {
		return ErrInvalidFile
	}
	for key, value := range updates {
		if old, ok := saved[key]; ok && old == value {
			delete(updates, key)
		}
	}
	if len(updates) == 0 {
		return nil
	}
	if _, fields := config.ParseSettings(updates); len(fields) > 0 {
		return &ValidationError{Fields: fields}
	}

	// Match whole assignments so quoted payload lines never become settings.
	matched := make(map[string]bool)

	// A saved key has exactly one assignment, even if a commented example
	// precedes an active value or the file contains duplicate declarations.
	var output []string
	for _, line := range lines {
		match := envVarLineRegex.FindStringSubmatch(line)
		if match != nil {
			key := match[2]
			if value, ok := updates[key]; ok {
				if !matched[key] {
					updated, _ := updateEnvLine(line, key, value)
					output = append(output, updated)
					matched[key] = true
				}
				continue
			}
		}
		output = append(output, line)
	}
	keys := make([]string, 0, len(updates))
	for key := range updates {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		if !matched[key] {
			line, _ := updateEnvLine(key+"=", key, updates[key])
			output = append(output, line)
		}
	}

	result := joinLines(output, data)
	// Preserve every unrelated parsed value, including unusual valid dotenv syntax.
	literal, literalErr := config.ParseDotEnv([]byte(result), nil)
	if literalErr != nil {
		return ErrInvalidFile
	}
	for key, value := range saved {
		if _, changed := updates[key]; !changed {
			if next, exists := literal[key]; !exists || next != value {
				return ErrInvalidFile
			}
		}
	}
	for key, value := range updates {
		if value == defaultLookup[reverseFieldLookup(key)] {
			if _, active := literal[key]; active {
				return ErrInvalidFile
			}
		} else if literal[key] != value {
			return ErrInvalidFile
		}
	}
	// Validate the resulting file under the same lock used to publish it.
	values, parseErr := config.ParseDotEnv([]byte(result), os.LookupEnv)
	if parseErr != nil {
		return &ValidationError{[]config.FieldError{{Field: "config", Message: "configuration file could not be parsed"}}}
	}
	next, errs := config.ParseSavedSettings(values, s.startup)
	if len(errs) == 0 {
		errs = append(config.ValidateSettings(next), config.ValidateListeners(next)...)
	}
	if len(errs) > 0 {
		return &ValidationError{errs}
	}
	// Write a private sibling and publish it atomically. Concurrent updates
	// serialize the complete read/modify/write operation above.
	file, err := os.CreateTemp(filepath.Dir(path), ".ffuuzz-env-*")
	if err != nil {
		return err
	}
	tmp := file.Name()
	defer func() { _ = os.Remove(tmp) }()
	if _, err = file.WriteString(result); err == nil {
		err = file.Sync()
	}
	closeErr := file.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// Rename publishes the file; syncing its directory makes the new name durable.
	directory, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	return directory.Sync()
}

// splitEnvStatements keeps multiline quotes inside one assignment in a single pass.
func splitEnvStatements(text string) []string {
	var result []string
	for start := 0; ; {
		end := strings.IndexByte(text[start:], '\n')
		if end < 0 {
			end = len(text)
		} else {
			end += start
		}
		match := envVarLineRegex.FindStringSubmatchIndex(text[start:end])
		if match != nil && match[2] < 0 && match[6] < match[7] {
			value := start + match[6]
			quote := text[value]
			if quote == '\'' || quote == '"' {
				for cursor := value + 1; cursor < len(text); cursor++ {
					if text[cursor] == '\\' {
						cursor++
						continue
					}
					if text[cursor] == quote {
						end = strings.IndexByte(text[cursor+1:], '\n')
						if end < 0 {
							end = len(text)
						} else {
							end += cursor + 1
						}
						break
					}
				}
			}
		}
		result = append(result, text[start:end])
		if end == len(text) {
			return result
		}
		start = end + 1
	}
}

// updateEnvLine attempts to replace the value in an .env line matching envKey.
// Returns the new line and true if the line matched; otherwise "" and false.
// If the new value equals the default, the line is commented out.
// If the new value differs from the default, the line is uncommented/updated.
func updateEnvLine(line, envKey, newVal string) (string, bool) {
	matches := envVarLineRegex.FindStringSubmatch(line)
	if matches == nil {
		return "", false
	}
	if matches[2] != envKey {
		return "", false
	}

	defaultVal := defaultLookup[reverseFieldLookup(envKey)]

	// If the new value matches the default, comment it out.
	if newVal == defaultVal {
		return fmt.Sprintf("#%s=%s", envKey, defaultVal), true
	}

	// Otherwise, ensure the line is active and updated.
	return formatEnvAssignment(envKey, newVal), true
}

// collectUpdates flattens the Update into a map of env var names to
// their string representation.
func collectUpdates(req Update) map[string]string {
	updates := make(map[string]string)
	add := func(field, value string) { updates[fieldNameToEnvKey[field]] = value }
	addStr := func(field string, value *string) {
		if value != nil && ((field != "llm.api_key" && field != "database_uri") || *value != MaskedAPIKey) {
			add(field, *value)
		}
	}
	addBool := func(field string, value *bool) {
		if value != nil {
			add(field, strconv.FormatBool(*value))
		}
	}
	addInt := func(field string, value *int) {
		if value != nil {
			add(field, strconv.Itoa(*value))
		}
	}
	addStr("api_address", req.APIAddress)
	addStr("proxy_address", req.ProxyAddress)
	addStr("database_uri", req.DatabaseURI)
	addStr("artifact_dir", req.ArtifactDir)
	addStr("req_timeout", req.ReqTimeout)
	addStr("shutdown_timeout", req.ShutdownTimeout)
	addInt("workers", req.Workers)
	addInt("rps", req.RPS)
	if req.Runtime != nil {
		addInt("runtime.max_workers", req.Runtime.MaxWorkers)
		addInt("runtime.rps", req.Runtime.RPS)
	}
	addInt("max_body_bytes", req.MaxBodyBytes)
	addBool("tls_skip_verify", req.TLSSkipVerify)
	if req.TLS != nil {
		addStr("tls.min_version", req.TLS.MinVersion)
		addStr("tls.handshake_timeout", req.TLS.HandshakeTimeout)
		addBool("tls.disable_session_tickets", req.TLS.DisableSessionTickets)
	}
	if req.CertCache != nil {
		addInt("cert_cache.max_entries", req.CertCache.MaxEntries)
		addBool("cert_cache.memory_only", req.CertCache.MemoryOnly)
		addStr("cert_cache.cert_dir", req.CertCache.CertDir)
	}
	if req.LLM != nil {
		addBool("llm.enabled", req.LLM.Enabled)
		addStr("llm.mode", req.LLM.Mode)
		addStr("llm.managed_model", req.LLM.ManagedModel)
		addStr("llm.provider", req.LLM.Provider)
		addStr("llm.api_key", req.LLM.APIKey)
		addStr("llm.base_url", req.LLM.BaseURL)
		addStr("llm.model", req.LLM.Model)
		addStr("llm.response_format", req.LLM.ResponseFormat)
		addInt("llm.max_tokens", req.LLM.MaxTokens)
		addInt("llm.context_tokens", req.LLM.ContextTokens)
		addStr("llm.context_preflight", req.LLM.ContextPreflight)
		addStr("llm.timeout", req.LLM.Timeout)
	}
	return updates
}

var plainEnvValue = regexp.MustCompile(`^[A-Za-z0-9_./:@%+,-]+$`)

// API values are literal strings. Escaped dollars survive startup expansion.
func formatEnvAssignment(key, value string) string {
	if plainEnvValue.MatchString(value) {
		return key + "=" + value
	}
	line, _ := godotenv.Marshal(map[string]string{key: value})
	return line
}

// reverseFieldLookup maps an env key back to a field path for default lookup.
func reverseFieldLookup(envKey string) string {
	for field, key := range fieldNameToEnvKey {
		if key == envKey {
			return field
		}
	}
	return ""
}

// joinLines joins output lines preserving the trailing newline behavior of
// the original file.
func joinLines(lines []string, originalData []byte) string {
	result := strings.Join(lines, "\n")

	// Strip trailing newline from last line if original had no trailing content.
	if len(originalData) > 0 && originalData[len(originalData)-1] != '\n' {
		result = strings.TrimRight(result, "\n")
	}
	return result
}
