package contract

// ErrorKind describes application outcomes independently of REST or MCP framing.
type ErrorKind string

const (
	KindInvalid          ErrorKind = "invalid"
	KindUnauthenticated  ErrorKind = "unauthenticated"
	KindForbidden        ErrorKind = "forbidden"
	KindNotFound         ErrorKind = "not_found"
	KindConflict         ErrorKind = "conflict"
	KindRequestTimeout   ErrorKind = "request_timeout"
	KindTooLarge         ErrorKind = "too_large"
	KindUnsupportedMedia ErrorKind = "unsupported_media"
	KindUnprocessable    ErrorKind = "unprocessable"
	KindBusy             ErrorKind = "busy"
	KindCanceled         ErrorKind = "canceled"
	KindInternal         ErrorKind = "internal"
	KindNotImplemented   ErrorKind = "not_implemented"
	KindBadUpstream      ErrorKind = "bad_upstream"
	KindUnavailable      ErrorKind = "unavailable"
	KindTimeout          ErrorKind = "timeout"
	KindStorageLimit     ErrorKind = "storage_limit"
)
