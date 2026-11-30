package browserinstall

import (
	"context"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"
	"time"
)

func TestChromeRejectsAnAdHocSignedLookalike(t *testing.T) {
	bundle := filepath.Join(t.TempDir(), "Google Chrome.app")
	executable := filepath.Join(bundle, "Contents", "MacOS", "Google Chrome")
	if err := os.MkdirAll(filepath.Dir(executable), 0700); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile("/usr/bin/true")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(executable, data, 0700); err != nil {
		t.Fatal(err)
	}
	metadata := `<?xml version="1.0" encoding="UTF-8"?><!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd"><plist version="1.0"><dict><key>CFBundleIdentifier</key><string>com.google.Chrome</string><key>CFBundleExecutable</key><string>Google Chrome</string><key>CFBundleShortVersionString</key><string>150.0.1.2</string><key>CFBundlePackageType</key><string>APPL</string></dict></plist>`
	if err := os.WriteFile(filepath.Join(bundle, "Contents", "Info.plist"), []byte(metadata), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "/usr/bin/codesign", "--force", "--sign", "-", "--timestamp=none", bundle)
	command.Env = Environment()
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatal("could not sign the test fixture", err, string(output))
	}
	if _, err := chromeCommand(ctx, "/usr/bin/codesign", "--verify", "--deep", "--strict", "--all-architectures", bundle); err != nil {
		t.Fatal("test fixture must have a valid signature before checking its publisher", err)
	}
	if _, err := verifyChromeBundle(ctx, bundle); !errors.Is(err, ErrInvalid) {
		t.Fatal("lookalike publisher was accepted", err)
	}
}

func TestInstalledChromeVerification(t *testing.T) {
	if os.Getenv("FFUUZZ_TEST_INSTALLED_CHROME") != "1" {
		t.Skip("installed Chrome verification is opt-in")
	}
	installation, err := Crawler(context.Background(), "")
	if err != nil || !installation.Verified || installation.Version == "" {
		t.Fatal("installed Chrome did not verify", installation, err)
	}
	if err := installation.Check(context.Background()); err != nil {
		t.Fatal("selected installation did not reverify", err)
	}
}

// Compile the production argument with Apple's parser, without requiring installed Chrome.
func TestChromeSigningRequirementIsLiteralSource(t *testing.T) {
	output := filepath.Join(t.TempDir(), "requirement.bin")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if data, err := exec.CommandContext(ctx, "/usr/bin/csreq", "-r", chromeSigningRequirement, "-b", output).CombinedOutput(); err != nil {
		t.Fatalf("publisher requirement must be literal source: %v: %s", err, data)
	}
	if info, err := os.Stat(output); err != nil || info.Size() == 0 {
		t.Fatal("publisher requirement was not compiled", err)
	}
}

func TestChromeStructuredVersions(t *testing.T) {
	a, ok := numericVersion("14.10", 2, 3)
	if !ok {
		t.Fatal("valid version")
	}
	b, _ := numericVersion("14.9.9", 2, 3)
	if !versionGreater(a, b) {
		t.Fatal("lexicographic version comparison")
	}
	for _, text := range []string{"Google Chrome 150.0.1.2", "150.0.1", "150.0.1.x", "150.0.1.2 extra", "0.0.0.0", "-1.0.0.0"} {
		if _, ok := numericVersion(text, 4, 4); ok {
			t.Fatal("unstructured browser version accepted", text)
		}
	}
}

func TestChromeMachArchitectureAndMinimumOS(t *testing.T) {
	native, foreign := uint32(0x0100000c), uint32(0x01000007)
	if runtime.GOARCH == "amd64" {
		native, foreign = foreign, native
	}
	for _, tc := range []struct {
		name          string
		cpu, platform uint32
		valid         bool
	}{{"native", native, 1, true}, {"foreign", foreign, 1, false}, {"ios", native, 2, false}} {
		t.Run(tc.name, func(t *testing.T) {
			data := make([]byte, 56)
			for i, value := range []uint32{0xfeedfacf, tc.cpu, 0, 2, 1, 24, 0, 0, 0x32, 24, tc.platform, 14<<16 | 2<<8, 14<<16 | 2<<8, 0} {
				binary.LittleEndian.PutUint32(data[i*4:], value)
			}
			path := filepath.Join(t.TempDir(), "fake-executable")
			if err := os.WriteFile(path, data, 0o700); err != nil {
				t.Fatal(err)
			}
			minimum, err := chromeMachMinimum(path)
			if (err == nil) != tc.valid {
				t.Fatal(minimum, err)
			}
			if tc.valid && minimum != [4]uint32{14, 2, 0, 0} {
				t.Fatal(minimum)
			}
		})
	}
}
