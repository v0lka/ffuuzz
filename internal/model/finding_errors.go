package model

import "errors"

// ErrDuplicateFinding means the signature already exists in this campaign.
// Callers must not publish counters or artifacts for a rejected duplicate.
var ErrDuplicateFinding = errors.New("finding already exists")

// ErrFindingRejected guarantees that this insert did not reach COMMIT.
// Unknown commit outcomes must remain distinguishable from rejected writes.
var ErrFindingRejected = errors.New("finding insert rejected")
