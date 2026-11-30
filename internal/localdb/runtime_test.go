package localdb

import (
	"context"
	"crypto/sha256"
	"debug/macho"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func runtimeFixture(t *testing.T) (string, runtimeManifest) {
	t.Helper()
	bundle := filepath.Join(t.TempDir(), "Contents")
	manifest := runtimeManifest{Schema: 1, Version: "16.15", Major: 16, Platform: "darwin-arm64", Files: map[string]string{}}
	put := func(path string, data []byte, mode os.FileMode) {
		t.Helper()
		absolute := filepath.Join(bundle, path)
		if err := os.MkdirAll(filepath.Dir(absolute), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(absolute, data, mode); err != nil {
			t.Fatal(err)
		}
		hash := sha256.Sum256(data)
		manifest.Files[path] = hex.EncodeToString(hash[:])
	}
	header := make([]byte, 32)
	binary.LittleEndian.PutUint32(header[0:], macho.Magic64)
	binary.LittleEndian.PutUint32(header[4:], uint32(macho.CpuArm64))
	binary.LittleEndian.PutUint32(header[12:], uint32(macho.TypeExec))
	for _, program := range requiredPrograms {
		put("MacOS/pg/"+program, header, 0o700)
	}
	put("Frameworks/postgresql/private.dylib", []byte("fixture library"), 0o600)
	for _, name := range []string{"postgres.bki", "postgresql.conf.sample", "pg_hba.conf.sample", "pg_ident.conf.sample"} {
		put("Resources/postgresql/"+name, []byte("fixture bootstrap resource"), 0o600)
	}
	writeManifest(t, bundle, manifest)
	return bundle, manifest
}

func writeManifest(t *testing.T, bundle string, manifest runtimeManifest) {
	t.Helper()
	data, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bundle, "Resources/postgresql/runtime.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestRuntimeIntegrityCoverage(t *testing.T) {
	for _, name := range []string{"valid", "tampered", "missing", "unlisted", "symlink", "extra manifest path", "wrong architecture", "wrong platform", "canceled"} {
		t.Run(name, func(t *testing.T) {
			bundle, manifest := runtimeFixture(t)
			path := filepath.Join(bundle, "MacOS/pg/postgres")
			ctx := context.Background()
			switch name {
			case "tampered":
				if err := os.WriteFile(path, []byte("changed"), 0o700); err != nil {
					t.Fatal(err)
				}
			case "missing":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
			case "unlisted":
				if err := os.WriteFile(filepath.Join(bundle, "Frameworks/postgresql/extra"), []byte("extra"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "symlink":
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(bundle, "MacOS/pg/psql"), path); err != nil {
					t.Fatal(err)
				}
			case "extra manifest path":
				manifest.Files["../../outside"] = manifest.Files["MacOS/pg/postgres"]
				writeManifest(t, bundle, manifest)
			case "wrong architecture":
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				binary.LittleEndian.PutUint32(data[4:], uint32(macho.CpuAmd64))
				if err := os.WriteFile(path, data, 0o700); err != nil {
					t.Fatal(err)
				}
				hash := sha256.Sum256(data)
				manifest.Files["MacOS/pg/postgres"] = hex.EncodeToString(hash[:])
				writeManifest(t, bundle, manifest)
			case "wrong platform":
				manifest.Platform = "linux-arm64"
				writeManifest(t, bundle, manifest)
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			}
			canonical, got, err := verifyRuntime(ctx, bundle)
			if name == "valid" {
				want, _ := filepath.EvalSymlinks(bundle)
				if err != nil || canonical != want || got.serverVersion() != 160015 {
					t.Fatalf("valid bundle rejected: %v", err)
				}
			} else if name == "canceled" {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancellation lost: %v", err)
				}
			} else if !errors.Is(err, ErrIntegrity) {
				t.Fatalf("unsafe bundle accepted: %v", err)
			}
		})
	}
}

func TestBundledRuntimeFixture(t *testing.T) {
	bundle := os.Getenv("FFUUZZ_LOCALDB_TEST_BUNDLE")
	if bundle == "" {
		t.Skip("set FFUUZZ_LOCALDB_TEST_BUNDLE to verified .app/Contents")
	}
	ctx := t.Context()
	canonical, manifest, err := verifyRuntime(ctx, bundle)
	if err != nil {
		t.Fatal(err)
	}
	if err := verifyProgramVersions(ctx, canonical, manifest); err != nil {
		t.Fatal(err)
	}
}
