package browserinstall

import (
	"context"
	"debug/macho"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Chrome discovers and verifies ordinary Google Chrome without executing it.
func Chrome(ctx context.Context) (Installation, error) {
	return findChrome(ctx, chromeCandidatePaths(), verifyChromeBundle)
}

// Google's Developer ID requirement is also documented in Chromium's macOS
// signing and binary integrity checks. The bundle identifier excludes channels
// and unrelated applications signed by the same publisher.
// The leading '=' selects literal source; without it codesign expects a filename.
const chromeSigningRequirement = `=identifier "com.google.Chrome" and anchor apple generic and certificate 1[field.1.2.840.113635.100.6.2.6] exists and certificate leaf[field.1.2.840.113635.100.6.1.13] exists and certificate leaf[subject.OU] = "EQHXZ8M8AV"`

func chromeCandidatePaths() []string {
	paths := []string{"/Applications/Google Chrome.app"}
	if home, err := os.UserHomeDir(); err == nil {
		paths = append(paths, filepath.Join(home, "Applications", "Google Chrome.app"))
	}
	return paths
}

type chromeBundleInfo struct {
	Identifier string            `json:"CFBundleIdentifier"`
	Executable string            `json:"CFBundleExecutable"`
	Version    string            `json:"CFBundleShortVersionString"`
	MinimumOS  string            `json:"LSMinimumSystemVersion"`
	ArchMinOS  map[string]string `json:"LSMinimumSystemVersionByArchitecture"`
}

func verifyChromeBundle(ctx context.Context, bundle string) (Installation, error) {
	invalid := ErrInvalid
	unsupported := ErrUnsupported
	info, err := os.Lstat(bundle)
	if err != nil {
		return Installation{}, err
	}
	if !info.IsDir() { // A symlink at a standard bundle path is not an installation.
		return Installation{}, invalid
	}
	canonical, err := filepath.EvalSymlinks(bundle)
	if err != nil {
		return Installation{}, invalid
	}
	executable := filepath.Join(canonical, "Contents", "MacOS", "Google Chrome")
	resolved, err := filepath.EvalSymlinks(executable)
	if err != nil || resolved != executable {
		return Installation{}, invalid
	}
	info, err = os.Stat(executable)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return Installation{}, invalid
	}
	metadata, err := chromeCommand(ctx, "/usr/bin/plutil", "-convert", "json", "-o", "-", filepath.Join(canonical, "Contents", "Info.plist"))
	if err != nil {
		return Installation{}, invalid
	}
	var properties chromeBundleInfo
	if json.Unmarshal(metadata, &properties) != nil || properties.Identifier != "com.google.Chrome" || properties.Executable != "Google Chrome" {
		return Installation{}, invalid
	}
	if _, ok := numericVersion(properties.Version, 4, 4); !ok {
		return Installation{}, invalid
	}
	if _, err := chromeCommand(ctx, "/usr/bin/codesign", "--verify", "--deep", "--strict", "--all-architectures", canonical); err != nil {
		return Installation{}, invalid
	}
	// Nested helpers have their own identifiers. Apply the publisher and exact
	// application identity requirement to the outer application separately.
	if _, err := chromeCommand(ctx, "/usr/bin/codesign", "--verify", "--strict", "-R", chromeSigningRequirement, canonical); err != nil {
		return Installation{}, invalid
	}
	minimum, err := chromeMachMinimum(executable)
	if err != nil {
		return Installation{}, unsupported
	}
	architecture := "arm64"
	if runtime.GOARCH == "amd64" {
		architecture = "x86_64"
	}
	for _, text := range []string{properties.MinimumOS, properties.ArchMinOS[architecture]} {
		if text == "" {
			continue
		}
		version, ok := numericVersion(text, 2, 3)
		if !ok {
			return Installation{}, invalid
		}
		if versionGreater(version, minimum) {
			minimum = version
		}
	}
	currentText, err := chromeCommand(ctx, "/usr/bin/sw_vers", "-productVersion")
	current, ok := numericVersion(strings.TrimSpace(string(currentText)), 2, 3)
	if err != nil || !ok || versionGreater(minimum, current) {
		return Installation{}, unsupported
	}
	return Installation{Executable: executable, Version: properties.Version, Verified: true, bundle: canonical}, nil
}

func numericVersion(text string, minimum, maximum int) ([4]uint32, bool) {
	var version [4]uint32
	parts := strings.Split(text, ".")
	if len(parts) < minimum || len(parts) > maximum {
		return version, false
	}
	for i, part := range parts {
		if part == "" || strings.IndexFunc(part, func(r rune) bool { return r < '0' || r > '9' }) >= 0 {
			return version, false
		}
		number, err := strconv.ParseUint(part, 10, 32)
		if err != nil {
			return version, false
		}
		version[i] = uint32(number)
	}
	return version, version[0] > 0
}

func versionGreater(a, b [4]uint32) bool {
	for i := range a {
		if a[i] != b[i] {
			return a[i] > b[i]
		}
	}
	return false
}

func chromeMachMinimum(path string) ([4]uint32, error) {
	cpu := macho.CpuArm64
	if runtime.GOARCH == "amd64" {
		cpu = macho.CpuAmd64
	}
	var file *macho.File
	fat, err := macho.OpenFat(path)
	if err == nil {
		defer func() { _ = fat.Close() }()
		for _, arch := range fat.Arches {
			if arch.Cpu == cpu {
				file = arch.File
				break
			}
		}
	} else if errors.Is(err, macho.ErrNotFat) {
		file, err = macho.Open(path)
		if err == nil {
			defer func() { _ = file.Close() }()
		}
	}
	if err != nil || file == nil || file.Cpu != cpu || file.Type != macho.TypeExec {
		return [4]uint32{}, errors.New("unsupported executable")
	}
	var minimum [4]uint32
	found := false
	for _, load := range file.Loads {
		raw := load.Raw()
		if len(raw) < 16 {
			continue
		}
		command := file.ByteOrder.Uint32(raw)
		var packed uint32
		switch command {
		case 0x32: // LC_BUILD_VERSION, PLATFORM_MACOS.
			if len(raw) < 24 || file.ByteOrder.Uint32(raw[8:]) != 1 {
				continue
			}
			packed = file.ByteOrder.Uint32(raw[12:])
		case 0x24: // LC_VERSION_MIN_MACOSX.
			packed = file.ByteOrder.Uint32(raw[8:])
		default:
			continue
		}
		version := [4]uint32{packed >> 16, (packed >> 8) & 0xff, packed & 0xff}
		if versionGreater(version, minimum) {
			minimum = version
		}
		found = true
	}
	if !found || minimum[0] == 0 {
		return minimum, errors.New("missing macOS compatibility")
	}
	return minimum, nil
}

type chromeOutput struct{ data []byte }

func (b *chromeOutput) Write(p []byte) (int, error) {
	if remaining := (64 << 10) - len(b.data); remaining > 0 {
		b.data = append(b.data, p[:min(len(p), remaining)]...)
	}
	return len(p), nil
}

func chromeCommand(ctx context.Context, path string, args ...string) ([]byte, error) {
	command := exec.CommandContext(ctx, path, args...)
	command.Env = Environment()
	var output chromeOutput
	command.Stdout = &output
	command.Stderr = nil
	command.WaitDelay = time.Second
	err := command.Run()
	return output.data, err
}
