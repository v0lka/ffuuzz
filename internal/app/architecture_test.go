package app

import (
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// A package prefix includes descendants, rather than only its current root.
func packageWithin(path, root string) bool { return path == root || strings.HasPrefix(path, root+"/") }

func dependencyAllowed(pkg, imported string) bool {
	const prefix = "ffuuzz/internal/"
	if !strings.HasPrefix(imported, prefix) {
		return true
	}
	dependency := strings.TrimPrefix(imported, prefix)
	// Browser installation checks are a shared infrastructure leaf, not a capture manager.
	if packageWithin(pkg, "browserinstall") {
		return packageWithin(dependency, "browserinstall")
	}
	if packageWithin(dependency, "browserinstall") && !packageWithin(pkg, "browsercapture") && !packageWithin(pkg, "crawler") && !packageWithin(pkg, "cli") {
		return false
	}
	// Bundled database mechanics remain infrastructure selected only by composition.
	if packageWithin(dependency, "localdb") && !packageWithin(pkg, "cli") && !packageWithin(pkg, "localdb") {
		return false
	}
	if packageWithin(pkg, "localdb") {
		return packageWithin(dependency, "localdb")
	}
	// Only composition may import the adapter; task and execution cores cannot.
	if packageWithin(dependency, "autopilotadapter") && !packageWithin(pkg, "cli") && !packageWithin(pkg, "autopilotadapter") {
		return false
	}
	if packageWithin(pkg, "autopilotadapter") {
		return packageWithin(dependency, "autopilotadapter") || dependency == "autopilot" ||
			packageWithin(dependency, "autopilot/contract") || dependency == "operations" || dependency == "model" ||
			dependency == "autopilot/recon" || dependency == "autopilot/policy" || dependency == "endpoint"
	}
	// Asset and subprocess mechanics cannot reach model workflows, stores or
	// application services. CLI injects this owner through narrow lifecycle ports.
	if packageWithin(pkg, "localmodel") {
		return packageWithin(dependency, "localmodel")
	}
	// SQL adapters implement contracts; they must not depend on the service facade.
	if packageWithin(pkg, "db") && (dependency == "operations" || dependency == "autopilot") {
		return false
	}
	if packageWithin(pkg, "db") && packageWithin(dependency, "autopilot") {
		return packageWithin(dependency, "autopilot/contract")
	}
	if packageWithin(pkg, "autopilot/contract") {
		return packageWithin(dependency, "autopilot/contract")
	}
	if packageWithin(pkg, "autopilot") {
		return packageWithin(dependency, "autopilot") || dependency == "traffic"
	}
	// Runtime mechanics cannot reach back into subject services or concrete stores.
	if packageWithin(pkg, "operations/jobruntime") {
		return packageWithin(dependency, "operations/jobruntime") ||
			packageWithin(dependency, "operations/contract") || packageWithin(dependency, "model")
	}
	if packageWithin(pkg, "operations/contract") {
		return packageWithin(dependency, "operations/contract") || packageWithin(dependency, "model")
	}
	// All production packages, including newly added ones, obey transport boundaries.
	if packageWithin(dependency, "cli") && !packageWithin(pkg, "cli") {
		return false
	}
	for _, transport := range []string{"api", "mcp", "mitm", "grpcproxy"} {
		if packageWithin(dependency, transport) && !packageWithin(pkg, transport) && !packageWithin(pkg, "cli") {
			return false
		}
	}
	for _, pure := range []string{"model", "traffic", "app", "completion"} {
		if packageWithin(pkg, pure) {
			return false
		}
	}
	// Manual capture owns ports; concrete stores and other orchestrators belong to wiring.
	if packageWithin(pkg, "browsercapture") {
		for _, concrete := range []string{"db", "replayer", "operations", "engine", "crawler"} {
			if packageWithin(dependency, concrete) {
				return false
			}
		}
	}
	for _, domain := range []string{"operations", "anomaly", "triage", "engine"} {
		if !packageWithin(pkg, domain) {
			continue
		}
		if packageWithin(dependency, "db") {
			return false
		}
		if domain != "engine" && packageWithin(dependency, "engine") {
			return false
		}
		if (domain == "triage" || domain == "anomaly") && packageWithin(dependency, "replayer") {
			return false
		}
	}
	// Configuration persistence belongs to settings; HTTP must not become its owner again.
	if packageWithin(pkg, "settings") && (packageWithin(dependency, "operations") || packageWithin(dependency, "db") || packageWithin(dependency, "engine")) {
		return false
	}
	return true
}

func architectureViolations(root string) ([]string, error) {
	var violations []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			if entry.Name() == "testdata" || entry.Name() == "vendor" || strings.HasPrefix(entry.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		relative, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		pkg := filepath.ToSlash(relative)
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, im := range file.Imports {
			value, err := strconv.Unquote(im.Path.Value)
			if err != nil {
				return err
			}
			if !dependencyAllowed(pkg, value) {
				violations = append(violations, path+" imports forbidden package "+value)
			}
		}
		return nil
	})
	return violations, err
}

// Go enforces visibility and cycles; this test enforces project-specific directions.
func TestArchitectureDependencyBoundaries(t *testing.T) {
	_, source, _, _ := runtime.Caller(0)
	violations, err := architectureViolations(filepath.Dir(filepath.Dir(source)))
	if err != nil {
		t.Fatal(err)
	}
	for _, violation := range violations {
		t.Error(violation)
	}
}

// A newly introduced directory and a forbidden package's child remain covered.
func TestArchitectureChecksDescendantsAndNewPackages(t *testing.T) {
	for _, tc := range []struct {
		pkg, dependency string
		valid           bool
	}{
		{"browserinstall", "ffuuzz/internal/model", false},
		{"browserinstall/verify", "ffuuzz/internal/browsercapture", false},
		{"browsercapture", "ffuuzz/internal/browserinstall", true},
		{"crawler", "ffuuzz/internal/browserinstall", true},
		{"cli", "ffuuzz/internal/browserinstall", true},
		{"operations", "ffuuzz/internal/browserinstall", false},
		{"browsercapture", "ffuuzz/internal/db", false},
		{"browsercapture/session", "ffuuzz/internal/db/rows", false},
		{"browsercapture", "ffuuzz/internal/replayer", false},
		{"browsercapture/session", "ffuuzz/internal/replayer/http", false},
		{"browsercapture", "ffuuzz/internal/operations/contract", false},
		{"browsercapture/session", "ffuuzz/internal/engine", false},
		{"browsercapture", "ffuuzz/internal/crawler/browser", false},
		{"browsercapture", "ffuuzz/internal/model", true},
		{"browsercapture/session", "ffuuzz/internal/browsercapture/policy", true},
		{"cli/wiring", "ffuuzz/internal/browsercapture", true},
		{"operations", "ffuuzz/internal/browsercapture", true},
		{"operations/commands", "ffuuzz/internal/db/rows", false},
		{"cli/wiring", "ffuuzz/internal/localdb", true},
		{"engine", "ffuuzz/internal/localdb", false},
		{"localdb", "ffuuzz/internal/db", false},
		{"triage/checks", "ffuuzz/internal/replayer/http", false},
		{"newfeature/helpers", "ffuuzz/internal/api/dto", false},
		{"newfeature/helpers", "ffuuzz/internal/cli/runtime", false},
		{"operations/commands", "ffuuzz/internal/mitm", false},
		{"operations/commands", "ffuuzz/internal/grpcproxy/capture", false},
		{"newfeature/helpers", "ffuuzz/internal/mitm/tls", false},
		{"api/views", "ffuuzz/internal/grpcproxy", false},
		{"cli/wiring", "ffuuzz/internal/grpcproxy", true},
		{"mitm/tls", "ffuuzz/internal/mitm/headers", true},
		{"grpcproxy/streams", "ffuuzz/internal/grpcproxy", true},
		{"operations/queries", "ffuuzz/internal/model", true},
		{"operations/campaign", "ffuuzz/internal/operations/jobruntime", true},
		{"operations/jobruntime", "ffuuzz/internal/operations", false},
		{"operations/jobruntime/receipts", "ffuuzz/internal/operations/contract", true},
		{"operations/jobruntime", "ffuuzz/internal/triage", false},
		{"operations/contract", "ffuuzz/internal/operations/jobruntime", false},
		{"operations/contract", "ffuuzz/internal/model", true},
		{"db", "ffuuzz/internal/operations", false},
		{"db", "ffuuzz/internal/autopilot", false},
		{"db", "ffuuzz/internal/autopilot/contract", true},
		{"db/rows", "ffuuzz/internal/autopilot/helpers", false},
		{"autopilot", "ffuuzz/internal/db", false},
		{"autopilot/tools", "ffuuzz/internal/engine", false},
		{"autopilot/contract", "ffuuzz/internal/autopilot", false},
		{"autopilot", "ffuuzz/internal/autopilot/contract", true},
		{"autopilot", "ffuuzz/internal/traffic", true},
		{"autopilot/contract", "ffuuzz/internal/traffic", false},
		{"db/rows", "ffuuzz/internal/operations", false},
		{"db", "ffuuzz/internal/operations/contract", true},
		{"db", "ffuuzz/internal/operations/jobruntime", true},
		{"cli/wiring", "ffuuzz/internal/api", true},
		{"cli/wiring", "ffuuzz/internal/autopilotadapter/reports", true},
		{"autopilotadapter/reports", "ffuuzz/internal/autopilot", true},
		{"autopilotadapter/evidence", "ffuuzz/internal/autopilot/contract", true},
		{"autopilotadapter/reports", "ffuuzz/internal/operations", true},
		{"autopilotadapter/evidence", "ffuuzz/internal/model", true},
		{"autopilotadapter/recon/import", "ffuuzz/internal/autopilot/recon", true},
		{"autopilotadapter/recon/import", "ffuuzz/internal/autopilot/policy", true},
		{"autopilotadapter/recon/import", "ffuuzz/internal/endpoint", true},
		{"autopilotadapter/recon/import", "ffuuzz/internal/autopilot/roles", false},
		{"autopilotadapter/recon/import", "ffuuzz/internal/autopilot/recon/private", false},
		{"autopilotadapter/recon/import", "ffuuzz/internal/mutate", false},
		{"autopilotadapter/recon/import", "ffuuzz/internal/httputil", false},
		{"autopilotadapter/reports", "ffuuzz/internal/autopilotadapter/evidence", true},
		{"autopilotadapter/reports", "ffuuzz/internal/db/rows", false},
		{"autopilotadapter/reports", "ffuuzz/internal/engine/workers", false},
		{"autopilotadapter/reports", "ffuuzz/internal/cli/runtime", false},
		{"autopilotadapter/reports", "ffuuzz/internal/api/views", false},
		{"autopilotadapter/reports", "ffuuzz/internal/mcp/tools", false},
		{"autopilotadapter/reports", "ffuuzz/internal/replayer", false},
		{"autopilotadapter/reports", "ffuuzz/internal/llm", false},
		{"autopilot/tools", "ffuuzz/internal/autopilotadapter/reports", false},
		{"operations/queries", "ffuuzz/internal/autopilotadapter", false},
		{"db/rows", "ffuuzz/internal/autopilotadapter", false},
		{"engine/workers", "ffuuzz/internal/autopilotadapter", false},
		{"api/views", "ffuuzz/internal/autopilotadapter", false},
	} {
		t.Run(tc.pkg+"/"+tc.dependency, func(t *testing.T) {
			root := t.TempDir()
			dir := filepath.Join(root, filepath.FromSlash(tc.pkg))
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			source := "package fixture\nimport _ " + strconv.Quote(tc.dependency) + "\n"
			if err := os.WriteFile(filepath.Join(dir, "source.go"), []byte(source), 0600); err != nil {
				t.Fatal(err)
			}
			violations, err := architectureViolations(root)
			if err != nil || (len(violations) == 0) != tc.valid {
				t.Fatal(violations, err)
			}
		})
	}
}
