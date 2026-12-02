// Package buildinfo reads binary provenance and computes reproducible source identities.
package buildinfo

import (
	"runtime"
	"runtime/debug"

	"ffuuzz/internal/model"
)

// Release and SourceSHA256 are set by the build target, never inferred from an old commit.
var Release = "dev"
var SourceSHA256 string

func Current() *model.BuildInfo {
	out := &model.BuildInfo{Release: Release, SourceSHA256: SourceSHA256, GoVersion: runtime.Version()}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				out.Revision = setting.Value
			case "vcs.modified":
				if setting.Value == "true" || setting.Value == "false" {
					dirty := setting.Value == "true"
					out.Dirty = &dirty
				}
			}
		}
	}
	return model.CopyBuildInfo(out)
}
