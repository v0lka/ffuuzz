package model

// GroupingEvidence correlates diagnostics; it never proves a shared vulnerability.
// Fingerprints are hashes so response text and server paths stay in local artifacts.
type GroupingEvidence struct {
	Version     int    `json:"version"`
	Kind        string `json:"kind"`
	Fingerprint string `json:"fingerprint"`
}
