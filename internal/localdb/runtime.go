package localdb

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/macho"
	"encoding/hex"
	"encoding/json"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

func verifyProgramVersions(ctx context.Context, bundle string, manifest runtimeManifest) error {
	// Version probes have no data directory and cannot launch a postmaster.
	version := regexp.MustCompile(`\b` + regexp.QuoteMeta(manifest.Version) + `\b`)
	for _, program := range requiredPrograms {
		command := exec.CommandContext(ctx, filepath.Join(bundle, "MacOS", "pg", program), "--version")
		command.Env = processEnvironment(bundle)
		command.Stderr = io.Discard
		var output bytes.Buffer
		command.Stdout = &output
		if err := command.Run(); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return ErrIntegrity
		}
		if output.Len() > 4096 || !version.Match(output.Bytes()) {
			return ErrVersion
		}
	}
	return nil
}

var runtimeVersion = regexp.MustCompile(`^16\.([0-9]+)$`)

var requiredPrograms = []string{"postgres", "initdb", "pg_ctl", "pg_isready", "pg_controldata", "pg_dump", "pg_dumpall", "pg_restore", "psql"}
var runtimeTrees = []string{"MacOS/pg", "Frameworks/postgresql", "Resources/postgresql"}

type runtimeManifest struct {
	Schema   int               `json:"schema"`
	Version  string            `json:"version"`
	Major    int               `json:"major"`
	Platform string            `json:"platform"`
	Files    map[string]string `json:"files"`
}

func (r runtimeManifest) serverVersion() int {
	match := runtimeVersion.FindStringSubmatch(r.Version)
	if len(match) != 2 {
		return 0
	}
	minor, err := strconv.Atoi(match[1])
	if err != nil || minor < 0 || minor > 9999 {
		return 0
	}
	return r.Major*10000 + minor
}

// Every PG file is regular, in the declared trees, and covered by the signed manifest.
func verifyRuntime(ctx context.Context, bundle string) (string, runtimeManifest, error) {
	var manifest runtimeManifest
	canonical, err := filepath.EvalSymlinks(bundle)
	if err != nil {
		return "", manifest, ErrIntegrity
	}
	root, err := os.OpenRoot(canonical)
	if err != nil {
		return "", manifest, ErrIntegrity
	}
	defer func() { _ = root.Close() }()
	info, err := root.Lstat("Resources/postgresql/runtime.json")
	if err != nil || !info.Mode().IsRegular() || info.Size() > 4<<20 {
		return "", manifest, ErrIntegrity
	}
	data, err := root.ReadFile("Resources/postgresql/runtime.json")
	if err != nil {
		return "", manifest, ErrIntegrity
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil || manifest.Schema != 1 || manifest.Platform != "darwin-arm64" || manifest.Major != 16 || manifest.serverVersion() == 0 {
		return "", manifest, ErrIntegrity
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return "", manifest, ErrIntegrity
	}
	seen := make(map[string]bool)
	for _, tree := range runtimeTrees {
		err = fs.WalkDir(root.FS(), tree, func(path string, entry fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return ErrIntegrity
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if entry.IsDir() {
				return nil
			}
			if !entry.Type().IsRegular() {
				return ErrIntegrity
			}
			if path == "Resources/postgresql/runtime.json" {
				return nil
			}
			expected, exists := manifest.Files[path]
			if !exists || len(expected) != 64 {
				return ErrIntegrity
			}
			f, err := root.Open(path)
			if err != nil {
				return ErrIntegrity
			}
			hash := sha256.New()
			_, copyErr := io.Copy(hash, &contextReader{ctx: ctx, input: f})
			closeErr := f.Close()
			if copyErr != nil {
				return copyErr
			}
			if closeErr != nil || hex.EncodeToString(hash.Sum(nil)) != expected {
				return ErrIntegrity
			}
			seen[path] = true
			return nil
		})
		if err != nil {
			return "", manifest, err
		}
	}
	if len(seen) == 0 || len(seen) != len(manifest.Files) {
		return "", manifest, ErrIntegrity
	}
	for _, program := range requiredPrograms {
		path := "MacOS/pg/" + program
		if !seen[path] {
			return "", manifest, ErrIntegrity
		}
		info, err := root.Stat(path)
		if err != nil || info.Mode().Perm()&0o111 == 0 || !arm64Executable(filepath.Join(canonical, path)) {
			return "", manifest, ErrIntegrity
		}
	}
	for _, path := range []string{"Resources/postgresql/postgres.bki", "Resources/postgresql/postgresql.conf.sample", "Resources/postgresql/pg_hba.conf.sample", "Resources/postgresql/pg_ident.conf.sample"} {
		if !seen[path] {
			return "", manifest, ErrIntegrity
		}
	}
	return canonical, manifest, nil
}

type contextReader struct {
	ctx   context.Context
	input io.Reader
}

func (r *contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.input.Read(p)
}

func arm64Executable(path string) bool {
	f, err := macho.Open(path)
	if err == nil {
		defer func() { _ = f.Close() }()
		return f.Cpu == macho.CpuArm64 && f.Type == macho.TypeExec
	}
	fat, err := macho.OpenFat(path)
	if err != nil {
		return false
	}
	defer func() { _ = fat.Close() }()
	for _, arch := range fat.Arches {
		if arch.Cpu == macho.CpuArm64 && arch.Type == macho.TypeExec {
			return true
		}
	}
	return false
}
