package roles

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"testing"
)

func profileFixture(role, tools string) string {
	return "---\nname: " + role + "\ndescription: A bounded role.\ntools: " + tools + "\nmax-steps: 12\nallow-redelegate: false\n---\nFollow the host schema.\n"
}

func TestTrustedProfilesAndOwnedPreferences(t *testing.T) {
	profiles, err := LoadProfiles()
	if err != nil || len(profiles) != 4 {
		t.Fatalf("load profiles: %v, %d", err, len(profiles))
	}
	for _, role := range []string{"recon", "fuzzer", "triage", "reporter"} {
		profile, exists := profiles[role]
		if !exists || profile.RoleID != role || profile.MaxSteps != 12 || !strings.Contains(profile.Body, "finish") || !profilePreference(role, profile.Preference) {
			t.Fatalf("unexpected trusted profile %s: %#v", role, profile)
		}
		raw, err := profileFiles.ReadFile("profiles/" + role + "/AGENT.md")
		if err != nil {
			t.Fatal(err)
		}
		digest := sha256.Sum256(raw)
		if profile.SHA256 != hex.EncodeToString(digest[:]) {
			t.Fatal("profile digest does not identify exact trusted bytes")
		}
	}
	profiles["fuzzer"].Preference.([]string)[0] = "execute"
	profiles["recon"] = Profile{}
	delete(profiles, "triage")
	again, err := LoadProfiles()
	if err != nil || len(again) != 4 || again["recon"].Body == "" || !profilePreference("fuzzer", again["fuzzer"].Preference) {
		t.Fatal("a caller modified the trusted catalog")
	}
}

func TestProfileRejectsInvalidOrWideningDeclarations(t *testing.T) {
	base := profileFixture("recon", "read-only")
	cases := map[string]string{
		"missing opening":       strings.TrimPrefix(base, "---\n"),
		"prose before metadata": "unexpected\n" + base,
		"missing closing":       strings.Replace(base, "\n---\nFollow", "\nFollow", 1),
		"empty directive":       strings.Replace(base, "Follow the host schema.", " \n\t", 1),
		"wrong role":            strings.Replace(base, "name: recon", "name: fuzzer", 1),
		"missing description":   strings.Replace(base, "description: A bounded role.\n", "", 1),
		"blank description":     strings.Replace(base, "A bounded role.", "'  '", 1),
		"duplicate key":         strings.Replace(base, "name: recon", "name: recon\nname: recon", 1),
		"unknown field":         strings.Replace(base, "name: recon", "name: recon\nallow-execute: true", 1),
		"model override":        strings.Replace(base, "name: recon", "name: recon\nmodel: local-model", 1),
		"empty model override":  strings.Replace(base, "name: recon", "name: recon\nmodel: ''", 1),
		"skill override":        strings.Replace(base, "name: recon", "name: recon\nskills: inspection", 1),
		"empty skill override":  strings.Replace(base, "name: recon", "name: recon\nskills: ''", 1),
		"redelegation":          strings.Replace(base, "allow-redelegate: false", "allow-redelegate: true", 1),
		"missing redelegation":  strings.Replace(base, "allow-redelegate: false\n", "", 1),
		"too many steps":        strings.Replace(base, "max-steps: 12", "max-steps: 13", 1),
		"derived steps":         strings.Replace(base, "max-steps: 12", "max-steps: 0", 1),
		"negative steps":        strings.Replace(base, "max-steps: 12", "max-steps: -1", 1),
		"missing steps":         strings.Replace(base, "max-steps: 12\n", "", 1),
		"string steps":          strings.Replace(base, "max-steps: 12", "max-steps: '12'", 1),
		"null metadata":         strings.Replace(base, "description: A bounded role.", "description: null", 1),
		"nonstr metadata":       strings.Replace(base, "description: A bounded role.", "description: 42", 1),
		"anchor":                strings.Replace(base, "description: A bounded role.", "description: &description A bounded role.", 1),
		"alias":                 strings.Replace(base, "tools: read-only", "tools: *description", 1),
		"merge":                 strings.Replace(base, "name: recon", "name: recon\n<<: {tools: all}", 1),
		"tag":                   strings.Replace(base, "name: recon", "name: !custom recon", 1),
		"extra yaml document":   strings.Replace(base, "allow-redelegate: false", "allow-redelegate: false\n...\n--- !!map\nname: recon", 1),
		"full toolset":          strings.Replace(base, "tools: read-only", "tools: all", 1),
		"missing toolset":       strings.Replace(base, "tools: read-only\n", "", 1),
		"unknown group":         strings.Replace(base, "tools: read-only", "tools: read-anything", 1),
		"duplicate group":       strings.Replace(base, "tools: read-only", "tools: remote-read,remote_read", 1),
		"write group":           strings.Replace(base, "tools: read-only", "tools: remote-write", 1),
		"null byte":             base + "\x00",
		"escaped null":          strings.Replace(base, "description: A bounded role.", "description: \"A\\0role\"", 1),
		"bad utf8":              base + string([]byte{0xff}),
		"oversized body":        base + strings.Repeat("x", 16<<10),
		"oversized file":        base + strings.Repeat("x", 24<<10),
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := ParseProfile("recon", []byte(raw)); !errors.Is(err, ErrInvalidProfile) {
				t.Fatalf("invalid profile accepted: %v", err)
			}
		})
	}
	if _, err := ParseProfile("planner", []byte(base)); !errors.Is(err, ErrInvalidProfile) {
		t.Fatal("a nonchild role was accepted")
	}
}

func TestProfileRequiresCurrentRoleGroupsAndExplicitBounds(t *testing.T) {
	for _, tc := range []struct {
		role, groups string
	}{
		{"fuzzer", "remote-write,remote-read"},
		{"triage", "remote-read,remote-write"},
		{"reporter", "read-only"},
	} {
		raw := profileFixture(tc.role, tc.groups)
		raw = strings.Replace(raw, "max-steps: 12", "max-steps: 1", 1)
		profile, err := ParseProfile(tc.role, []byte(raw))
		if err != nil || profile.MaxSteps != 1 {
			t.Fatalf("valid profile failed: %s %v", tc.role, err)
		}
	}
	for _, tc := range []struct {
		role, groups string
	}{
		{"triage", "remote-read"},
		{"fuzzer", "read-only"},
		{"reporter", "remote-read,remote-write"},
		{"recon", "local-read,remote-read"},
	} {
		if _, err := ParseProfile(tc.role, []byte(profileFixture(tc.role, tc.groups))); !errors.Is(err, ErrInvalidProfile) {
			t.Fatalf("unexpected group budget accepted for %s", tc.role)
		}
	}
}
