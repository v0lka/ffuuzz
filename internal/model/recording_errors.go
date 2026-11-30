package model

import "errors"

// ErrRecordingsInUse identifies a rejected deletion without coupling consumers
// to a particular storage implementation.
var ErrRecordingsInUse = errors.New("recordings are referenced by campaigns or findings")

// ErrRecordingReadLimit rejects oversized previews without loading private payloads.
var ErrRecordingReadLimit = errors.New("recording preview exceeds read limits")
