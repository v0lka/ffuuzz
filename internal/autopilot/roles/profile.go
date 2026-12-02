package roles

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"io"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/v0lka/sp4rk/agents"
	"gopkg.in/yaml.v3"
)

//go:embed profiles/recon/AGENT.md profiles/fuzzer/AGENT.md profiles/triage/AGENT.md profiles/reporter/AGENT.md
var profileFiles embed.FS

var ErrInvalidProfile = errors.New("invalid autopilot role profile")

// Profile describes one trusted, embedded child directive. Preference is the
// native sp4rk group preference; exact host tool names remain authoritative.
// Every load owns its preference slice so callers cannot alter another load.
type Profile struct {
	RoleID     string
	Body       string
	SHA256     string
	MaxSteps   int
	Preference any
}

// LoadProfiles loads only the four profiles shipped with this binary. It never
// discovers user directories or silently skips an invalid profile.
func LoadProfiles() (map[string]Profile, error) {
	profiles := make(map[string]Profile, 4)
	for _, role := range []string{"recon", "fuzzer", "triage", "reporter"} {
		raw, err := profileFiles.ReadFile("profiles/" + role + "/AGENT.md")
		if err != nil {
			return nil, ErrInvalidProfile
		}
		profile, err := ParseProfile(role, raw)
		if err != nil {
			return nil, err
		}
		profiles[role] = profile
	}
	return profiles, nil
}

// ParseProfile strictly validates trusted AGENT.md bytes before constructing a
// native SDK Agent. Unlike SDK discovery, an invalid declaration fails closed.
// Model/skill overrides and child redelegation cannot be enabled by a profile.
func ParseProfile(role string, raw []byte) (Profile, error) {
	if !profileRole(role) || len(raw) == 0 || len(raw) > 24<<10 || !utf8.Valid(raw) || bytes.ContainsRune(raw, '\x00') {
		return Profile{}, ErrInvalidProfile
	}
	frontmatter, body, ok := splitProfile(raw)
	if !ok || len(body) > 16<<10 {
		return Profile{}, ErrInvalidProfile
	}
	var document yaml.Node
	decoder := yaml.NewDecoder(bytes.NewReader(frontmatter))
	if decoder.Decode(&document) != nil || decoder.Decode(new(yaml.Node)) != io.EOF || !validMetadataNode(&document) {
		return Profile{}, ErrInvalidProfile
	}
	var metadata agents.AgentMetadata
	decoder = yaml.NewDecoder(bytes.NewReader(frontmatter))
	decoder.KnownFields(true)
	if decoder.Decode(&metadata) != nil || metadata.Name != role || strings.TrimSpace(metadata.Description) == "" || len(metadata.Description) > 2048 || strings.ContainsRune(metadata.Description, '\x00') ||
		metadata.MaxSteps < 1 || metadata.MaxSteps > 12 || metadata.AllowRedelegate || metadata.Model != "" || metadata.Skills != "" || len(metadata.Color) > 64 || strings.ContainsRune(metadata.Color, '\x00') {
		return Profile{}, ErrInvalidProfile
	}
	profile := agents.Agent{Metadata: metadata, Body: body}
	preference, err := profile.ToolPreferenceWithError()
	if err != nil || !profilePreference(role, preference) {
		return Profile{}, ErrInvalidProfile
	}
	if groups, ok := preference.([]string); ok {
		preference = append([]string(nil), groups...)
	}
	digest := sha256.Sum256(raw)
	return Profile{RoleID: role, Body: body, SHA256: hex.EncodeToString(digest[:]), MaxSteps: metadata.MaxSteps, Preference: preference}, nil
}

func profileRole(role string) bool {
	return role == "recon" || role == "fuzzer" || role == "triage" || role == "reporter"
}

func splitProfile(raw []byte) ([]byte, string, bool) {
	// Delimiters occupy complete lines; prose or a BOM before metadata is invalid.
	lines := bytes.Split(raw, []byte{'\n'})
	if len(lines) < 3 || !bytes.Equal(bytes.TrimSuffix(lines[0], []byte{'\r'}), []byte("---")) {
		return nil, "", false
	}
	for i := 1; i < len(lines); i++ {
		if !bytes.Equal(bytes.TrimSuffix(lines[i], []byte{'\r'}), []byte("---")) {
			continue
		}
		body := strings.TrimSpace(string(bytes.Join(lines[i+1:], []byte{'\n'})))
		if body == "" {
			return nil, "", false
		}
		return bytes.Join(lines[1:i], []byte{'\n'}), body, true
	}
	return nil, "", false
}

func validMetadataNode(document *yaml.Node) bool {
	if document.Kind != yaml.DocumentNode || len(document.Content) != 1 || document.Anchor != "" {
		return false
	}
	root := document.Content[0]
	if root.Kind != yaml.MappingNode || root.Tag != "!!map" || root.Anchor != "" || len(root.Content)%2 != 0 {
		return false
	}
	// model and skills are deliberately absent, even when set to empty values.
	fields := map[string]string{
		"name": "!!str", "description": "!!str", "tools": "!!str",
		"max-steps": "!!int", "allow-redelegate": "!!bool", "hidden": "!!bool", "color": "!!str",
	}
	seen := make(map[string]bool, len(fields))
	for i := 0; i < len(root.Content); i += 2 {
		key, value := root.Content[i], root.Content[i+1]
		want, known := fields[key.Value]
		if key.Kind != yaml.ScalarNode || key.Tag != "!!str" || key.Anchor != "" || seen[key.Value] || !known ||
			value.Kind != yaml.ScalarNode || value.Tag != want || value.Anchor != "" || value.Alias != nil {
			return false
		}
		seen[key.Value] = true
	}
	return seen["name"] && seen["description"] && seen["tools"] && seen["max-steps"] && seen["allow-redelegate"]
}

func profilePreference(role string, preference any) bool {
	if role == "recon" || role == "reporter" {
		return preference == "read-only"
	}
	groups, ok := preference.([]string)
	if !ok {
		return false
	}
	groups = append([]string(nil), groups...)
	sort.Strings(groups)
	return len(groups) == 2 && groups[0] == "remote-read" && groups[1] == "remote-write"
}
