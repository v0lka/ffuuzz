package model

// RecordingFilter selects literal catalogue paths within optional origin components.
// PathPrefix remains literal; storage adapters own any query-specific encoding.
type RecordingFilter struct {
	Scheme     string
	Host       string
	Port       int
	PathPrefix string
}
