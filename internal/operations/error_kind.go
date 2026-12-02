package operations

import "ffuuzz/internal/operations/contract"

// Aliases preserve the application error contract for existing adapters.
type ErrorKind = contract.ErrorKind

const (
	KindInvalid          = contract.KindInvalid
	KindUnauthenticated  = contract.KindUnauthenticated
	KindForbidden        = contract.KindForbidden
	KindNotFound         = contract.KindNotFound
	KindConflict         = contract.KindConflict
	KindRequestTimeout   = contract.KindRequestTimeout
	KindTooLarge         = contract.KindTooLarge
	KindUnsupportedMedia = contract.KindUnsupportedMedia
	KindUnprocessable    = contract.KindUnprocessable
	KindBusy             = contract.KindBusy
	KindCanceled         = contract.KindCanceled
	KindInternal         = contract.KindInternal
	KindNotImplemented   = contract.KindNotImplemented
	KindBadUpstream      = contract.KindBadUpstream
	KindUnavailable      = contract.KindUnavailable
	KindTimeout          = contract.KindTimeout
	KindStorageLimit     = contract.KindStorageLimit
)
