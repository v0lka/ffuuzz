package buildinfo

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// A fixed allowlist includes untracked/uncommitted build inputs and excludes local secrets.
func SourceDigest(root string) (string, error) {
	var paths []string
	for _, base := range []string{"cmd", "internal", "web/src", "web/dist", "third_party/go-sdk", "third_party/pq", "desktop/macos", "scripts/macos"} {
		err := filepath.WalkDir(filepath.Join(root, base), func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() {
				if d.Name() == "testdata" || d.Name() == "__tests__" || base == "web/src" && d.Name() == "test" || base == "desktop/macos" && d.Name() == "tests" || d.Name() == "__pycache__" {
					return filepath.SkipDir
				}
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			ext := filepath.Ext(path)
			if strings.HasSuffix(path, "_test.go") || strings.Contains(d.Name(), ".test.") {
				return nil
			}
			if base == "desktop/macos" {
				if ext == ".swift" || ext == ".plist" {
					paths = append(paths, rel)
				}
				return nil
			}
			if base == "scripts/macos" {
				if !strings.HasPrefix(d.Name(), "test_") && (ext == ".py" || ext == ".sh" || ext == ".json") {
					paths = append(paths, rel)
				}
				return nil
			}
			if base == "web/dist" || ext == ".go" || ext == ".sql" || ext == ".ts" || ext == ".tsx" || ext == ".css" || ext == ".json" || ext == ".html" || ext == ".svg" || embeddedRoleProfileSource(rel) {
				paths = append(paths, rel)
			}
			return nil
		})
		if err != nil {
			return "", err
		}
	}
	// Source HTML/assets and local dependency modules affect builds before dist exists.
	paths = append(paths, "Makefile", "go.mod", "go.sum", "web/embed.go", "web/index.html", "web/package.json", "web/package-lock.json", "web/vite.config.ts", "web/tsconfig.json", "third_party/go-sdk/go.mod", "third_party/go-sdk/go.sum", "third_party/pq/go.mod")
	sort.Strings(paths)
	h := sha256.New()
	for _, path := range paths {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
		if err != nil {
			return "", err
		}
		// Length framing makes path/content boundaries unambiguous.
		_ = binary.Write(h, binary.BigEndian, uint64(len(path)))
		_, _ = h.Write([]byte(path))
		_ = binary.Write(h, binary.BigEndian, uint64(len(b)))
		_, _ = h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// These are the four Markdown build inputs embedded by roles/profile.go.
// Do not broaden this to arbitrary agent files, documentation or local notes.
func embeddedRoleProfileSource(path string) bool {
	switch path {
	case "internal/autopilot/roles/profiles/recon/AGENT.md",
		"internal/autopilot/roles/profiles/fuzzer/AGENT.md",
		"internal/autopilot/roles/profiles/triage/AGENT.md",
		"internal/autopilot/roles/profiles/reporter/AGENT.md":
		return true
	default:
		return false
	}
}
