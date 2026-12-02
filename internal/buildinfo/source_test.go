package buildinfo

import (
	"os"
	"path/filepath"
	"testing"
)

func sourceDigestFixture(t *testing.T) (string, func(string, string)) {
	t.Helper()
	root := t.TempDir()
	for _, dir := range []string{"cmd", "internal", "web/src", "web/dist", "third_party/go-sdk", "third_party/pq", "desktop/macos", "scripts/macos"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, path)), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, path), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, path := range []string{"Makefile", "go.mod", "go.sum", "web/embed.go", "web/index.html", "web/package.json", "web/package-lock.json", "web/vite.config.ts", "web/tsconfig.json", "third_party/go-sdk/go.mod", "third_party/go-sdk/go.sum", "third_party/pq/go.mod"} {
		write(path, "fixture")
	}
	return root, write
}

// Native sources and build recipes belong to provenance; local outputs do not.
func TestSourceDigestTracksDesktopInputsWithoutLocalArtifacts(t *testing.T) {
	root, write := sourceDigestFixture(t)
	inputs := []string{"desktop/macos/main.swift", "desktop/macos/Info.plist", "scripts/macos/build_postgres.py", "scripts/macos/build_app.py", "Makefile"}
	for _, path := range inputs {
		write(path, "original")
	}
	original, err := SourceDigest(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{".env", "build/macos/FFUUZZ.app/Contents/MacOS/FFUUZZDesktop", "desktop/macos/private.md", "desktop/macos/tests/PolicyTests.swift", "scripts/macos/private.md", "scripts/macos/test_bundle.py", "scripts/macos/__pycache__/build_app.pyc"} {
		write(path, "PRIVATE_BUILD_CANARY")
	}
	if unchanged, err := SourceDigest(root); err != nil || unchanged != original {
		t.Fatal("local output, notes or tests changed the build identity", err)
	}
	for _, path := range inputs {
		t.Run(path, func(t *testing.T) {
			write(path, "changed")
			if changed, err := SourceDigest(root); err != nil || changed == original {
				t.Fatal("desktop input did not invalidate build identity", err)
			}
			write(path, "original")
			if restored, err := SourceDigest(root); err != nil || restored != original {
				t.Fatal("restored desktop input changed build identity", err)
			}
		})
	}
}

// Reproducibility must include inputs changed before a frontend rebuild or SDK update.
func TestSourceDigestTracksFrontendSourcesAndPatchedDependency(t *testing.T) {
	root, write := sourceDigestFixture(t)
	paths := []string{"web/index.html", "web/src/logo.svg", "web/src/view.html", "third_party/go-sdk/mcp/shared.go", "third_party/go-sdk/go.mod", "third_party/go-sdk/go.sum", "third_party/pq/conn.go", "third_party/pq/go.mod"}
	for _, path := range paths {
		write(path, "original")
	}
	original, err := SourceDigest(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			write(path, "changed")
			if changed, err := SourceDigest(root); err != nil || changed == original {
				t.Fatal("build input edit did not change source digest", err)
			}
			write(path, "original")
			if restored, err := SourceDigest(root); err != nil || restored != original {
				t.Fatal("restored input did not restore digest", err)
			}
		})
	}
}

func TestSourceDigestRejectsMissingRequiredBuildInputs(t *testing.T) {
	for _, path := range []string{"web/index.html", "third_party/go-sdk/go.mod", "third_party/go-sdk/go.sum", "third_party/pq/go.mod"} {
		t.Run(path, func(t *testing.T) {
			root, _ := sourceDigestFixture(t)
			if err := os.Remove(filepath.Join(root, path)); err != nil {
				t.Fatal(err)
			}
			if _, err := SourceDigest(root); err == nil {
				t.Fatal("missing required input accepted")
			}
		})
	}
}

func TestSourceDigestIncludesUncommittedInputsAndExcludesSecrets(t *testing.T) {
	root, write := sourceDigestFixture(t)
	write("internal/input.go", "first")
	first, err := SourceDigest(root)
	if err != nil {
		t.Fatal(err)
	}
	write(".env", "PRIVATE_KEY")
	write("internal/input_test.go", "test only")
	same, err := SourceDigest(root)
	if err != nil || same != first {
		t.Fatal(same, err)
	}
	write("internal/input.go", "uncommitted change")
	changed, err := SourceDigest(root)
	if err != nil || changed == first {
		t.Fatal(changed, err)
	}
	write("web/dist/index.html", "different embedded UI")
	embedded, err := SourceDigest(root)
	if err != nil || embedded == changed {
		t.Fatal(embedded, err)
	}
}

func TestSourceDigestTracksOnlyEmbeddedRoleProfilesAmongMarkdown(t *testing.T) {
	root, write := sourceDigestFixture(t)
	profiles := []string{
		"internal/autopilot/roles/profiles/recon/AGENT.md",
		"internal/autopilot/roles/profiles/fuzzer/AGENT.md",
		"internal/autopilot/roles/profiles/triage/AGENT.md",
		"internal/autopilot/roles/profiles/reporter/AGENT.md",
	}
	for _, path := range profiles {
		write(path, "embedded profile "+path)
	}
	original, err := SourceDigest(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		".env", "docs/private.md", "internal/README.md",
		"internal/autopilot/roles/profiles/reporter/README.md",
		"internal/autopilot/roles/profiles/reporter/private.md",
		"internal/autopilot/roles/profiles/custom/AGENT.md",
		"internal/autopilot/roles/profiles/reporter/nested/AGENT.md",
		"internal/autopilot/roles/profiles/reporter/AGENT.md.bak",
	} {
		write(path, "PRIVATE_NOTE_CANARY")
	}
	if unchanged, err := SourceDigest(root); err != nil || unchanged != original {
		t.Fatal("unembedded Markdown or local notes changed the build stamp", err)
	}
	for _, path := range profiles {
		write(path, "changed embedded profile")
		if changed, err := SourceDigest(root); err != nil || changed == original {
			t.Fatal("embedded profile edit did not change the build stamp", path, err)
		}
		write(path, "embedded profile "+path)
		if restored, err := SourceDigest(root); err != nil || restored != original {
			t.Fatal("restoring embedded bytes did not restore the build stamp", path, err)
		}
	}
	if err := os.Remove(filepath.Join(root, profiles[3])); err != nil {
		t.Fatal(err)
	}
	if missing, err := SourceDigest(root); err != nil || missing == original {
		t.Fatal("missing embedded profile did not invalidate the build stamp", err)
	}
}
