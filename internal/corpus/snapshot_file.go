package corpus

import (
	"ffuuzz/internal/privatetemp"
	"os"
)

// Corpus and exports use the same crash-safe private descriptor policy.
func newSnapshotFile() (*os.File, error) { return privatetemp.New() }
