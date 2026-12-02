package settings

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"

	"ffuuzz/internal/config"
	"github.com/lib/pq"
)

var ErrInvalidFile = errors.New("configuration file could not be parsed")
var ErrChanged = errors.New("saved configuration changed since it was read")

// Service edits one server-selected file; callers cannot choose arbitrary paths.
type Service struct {
	path        string
	runtime     map[string]RuntimeField
	revisionKey []byte
	startup     *config.Config
}

func New(path string, active *config.Config) *Service {
	// Keyed revisions detect stale edits without exposing a hash of saved secrets.
	s := &Service{path: path, revisionKey: []byte(rand.Text())}
	if active != nil {
		snapshot := *active
		snapshot.SettingOrigins = maps.Clone(active.SettingOrigins)
		snapshot.APIOrigins = slices.Clone(active.APIOrigins)
		s.startup = &snapshot
		s.runtime = make(map[string]RuntimeField)
		values := active.SettingValues()
		secrets := []string{active.LLM.APIKey, active.APIToken, active.ProxyToken, active.MCPToken}
		for _, backend := range active.LLMBackends {
			secrets = append(secrets, backend.Config.APIKey)
		}
		for _, dsn := range []string{active.DatabaseURI, active.ReadScaling.ReplicaURI} {
			secrets = append(secrets, dsn)
			// Match driver quoting and environment precedence for expanded credentials.
			if database, err := pq.NewConfig(dsn); err == nil {
				secrets = append(secrets, database.Password, database.Runtime["sslpassword"])
			}
		}
		for field, key := range config.SettingFields() {
			origin := active.SettingOrigins[field]
			if origin.Source == "" {
				origin.Source = config.SettingRuntime
			}
			value := values[key]
			// Runtime metadata must never disclose database credentials or model keys.
			masked := field == "database_uri" || field == "llm.api_key"
			// Expansion may copy a known secret into a normally public field.
			for _, secret := range secrets {
				if secret != "" && strings.Contains(value, secret) {
					masked = true
					break
				}
			}
			if masked && value != "" {
				value = MaskedAPIKey
			}
			s.runtime[field] = RuntimeField{Effective: value, Source: origin.Source, Fallback: origin.Fallback, Redacted: masked}
		}
	}
	return s
}

// Read returns literal saved settings and defaults, without expanding secrets.
func (s *Service) Read(ctx context.Context) (*View, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	values := make(map[string]string)
	data, err := os.ReadFile(s.path)
	if err == nil {
		values, err = config.ParseDotEnv(data, nil)
		if err != nil {
			return nil, ErrInvalidFile
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	view := BuildView(values)
	view.Revision = s.revision(data, err == nil)
	return &view, nil
}

// Revisions cover the exact file, including edits outside the settings API.
func (s *Service) revision(data []byte, exists bool) string {
	mac := hmac.New(sha256.New, s.revisionKey)
	if exists {
		_, _ = mac.Write([]byte{1})
	} else {
		_, _ = mac.Write([]byte{0})
	}
	_, _ = mac.Write(data)
	return hex.EncodeToString(mac.Sum(nil))
}

// Save validates partial input and the resulting file before atomic publication.
func (s *Service) Save(ctx context.Context, update Update) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.updateEnvFile(ctx, update)
}
