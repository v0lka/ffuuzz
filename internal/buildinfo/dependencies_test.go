package buildinfo

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Local replacements bypass module checksums; keep the reviewed snapshot explicit offline.
func TestPatchedDependenciesMatchManifests(t *testing.T) {
	_, source, _, _ := runtime.Caller(0)
	thirdParty := filepath.Join(filepath.Dir(source), "../../third_party")
	for _, name := range []string{"go-sdk", "pq"} {
		t.Run(name, func(t *testing.T) {
			manifest, err := os.ReadFile(filepath.Join(thirdParty, name+".sha256"))
			if err != nil {
				t.Fatal(err)
			}
			expected := map[string]bool{}
			for line := range strings.SplitSeq(strings.TrimSpace(string(manifest)), "\n") {
				hash, filename, ok := strings.Cut(line, "  ")
				if !ok || !filepath.IsLocal(filename) || len(hash) != sha256.Size*2 || expected[filename] {
					t.Fatal("invalid dependency manifest entry")
				}
				expected[filename] = true
				data, err := os.ReadFile(filepath.Join(thirdParty, name, filepath.FromSlash(filename)))
				if err != nil {
					t.Fatal(filename, err)
				}
				digest := sha256.Sum256(data)
				if hex.EncodeToString(digest[:]) != hash {
					t.Errorf("Dependency snapshot changed without manifest review: %s", filename)
				}
			}
			// A newly copied file must be reviewed as well as edits to existing files.
			if err := filepath.WalkDir(filepath.Join(thirdParty, name), func(path string, entry os.DirEntry, err error) error {
				if err != nil || entry.IsDir() {
					return err
				}
				relative, err := filepath.Rel(filepath.Join(thirdParty, name), path)
				if err != nil {
					return err
				}
				if !expected[filepath.ToSlash(relative)] {
					t.Errorf("unreviewed dependency snapshot file: %s", relative)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
