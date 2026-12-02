package model

// RecordingKind specifies execution semantics independently of endpoint grouping.
type RecordingKind string

const (
	RecordingIndependent  RecordingKind = "independent"
	RecordingScenario     RecordingKind = "scenario"
	RecordingUnclassified RecordingKind = "unclassified"
)

// Valid includes the deliberately unresolved state of migrated recordings.
func (k RecordingKind) Valid() bool {
	return k == RecordingIndependent || k == RecordingScenario || k == RecordingUnclassified
}

// ImportedRecording supplies the historical explicit-JSON scenario default.
// Database migration assigns unclassified explicitly; it never uses this default.
func ImportedRecording(s RecordingSession) RecordingSession {
	if s.Kind == "" {
		s.Kind = RecordingScenario
	}
	if s.Source == "" {
		s.Source = "json"
	}
	return s
}
