package model

import "regexp"

// Unknown historical identity remains nil; dirty=nil means the VCS state is unknown.
type BuildInfo struct {
	Release      string `json:"release"`
	Revision     string `json:"revision,omitempty"`
	Dirty        *bool  `json:"dirty,omitempty"`
	SourceSHA256 string `json:"source_sha256,omitempty"`
	GoVersion    string `json:"go_version"`
}

var buildRelease = regexp.MustCompile(`^(dev|v?[0-9]+\.[0-9]+\.[0-9]+([.+-][a-zA-Z0-9.-]+)?)$`)
var buildRevision = regexp.MustCompile(`^[a-f0-9]{7,64}$`)
var buildSource = regexp.MustCompile(`^[a-f0-9]{64}$`)
var buildGo = regexp.MustCompile(`^go[0-9]+\.[0-9]+(\.[0-9]+)?([a-zA-Z0-9.-]+)?$`)

// Reports accept only build metadata fields, never arbitrary provenance strings.
func CopyBuildInfo(in *BuildInfo) *BuildInfo {
	if in == nil {
		return nil
	}
	out := *in
	if len(out.Release) > 64 || !buildRelease.MatchString(out.Release) || len(out.GoVersion) > 64 || !buildGo.MatchString(out.GoVersion) {
		return nil
	}
	if out.Revision != "" && !buildRevision.MatchString(out.Revision) || out.SourceSHA256 != "" && !buildSource.MatchString(out.SourceSHA256) {
		return nil
	}
	if out.Dirty != nil {
		v := *out.Dirty
		out.Dirty = &v
	}
	return &out
}
