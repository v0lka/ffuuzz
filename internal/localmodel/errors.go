package localmodel

// A failure carries its category across consumer-owned ports while preserving
// sentinel identity. Its cause is always a fixed local error, never process output.
type runtimeFailure struct {
	code  string
	cause error
}

func (e *runtimeFailure) Error() string            { return e.cause.Error() }
func (e *runtimeFailure) Unwrap() error            { return e.cause }
func (e *runtimeFailure) ModelFailureCode() string { return e.code }

func (m *Manager) readinessFailure(code string, cause error) error {
	m.failed(code)
	return &runtimeFailure{code: code, cause: cause}
}
