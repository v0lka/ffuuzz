package model

import "errors"

var ErrStorageLimit = errors.New("storage budget exceeded")

// Limits bound retained logical data, not PostgreSQL WAL, indexes or Go RSS.
type StorageLimits struct {
	DatabaseBytes    int64 `json:"database_bytes"`
	DatabaseRows     int64 `json:"database_rows"`
	ArtifactBytes    int64 `json:"artifact_bytes"`
	ArtifactFiles    int   `json:"artifact_files"`
	CorpusBytes      int64 `json:"corpus_bytes"`
	CorpusExchanges  int   `json:"corpus_exchanges"`
	CorpusCacheBytes int64 `json:"corpus_cache_bytes"`
}

func DefaultStorageLimits() StorageLimits {
	return StorageLimits{DatabaseBytes: 1 << 30, DatabaseRows: 1000000, ArtifactBytes: 1 << 30, ArtifactFiles: 20000, CorpusBytes: 64 << 20, CorpusExchanges: 50000, CorpusCacheBytes: 8 << 20}
}
func (l StorageLimits) Validate() error {
	if l.DatabaseBytes < 1 || l.DatabaseBytes > 1<<40 || l.DatabaseRows < 1 || l.DatabaseRows > 100000000 || l.ArtifactBytes < 1 || l.ArtifactBytes > 1<<40 || l.ArtifactFiles < 1 || l.ArtifactFiles > 10000000 || l.CorpusBytes < 1 || l.CorpusBytes > 1<<30 || l.CorpusExchanges < 1 || l.CorpusExchanges > 1000000 || l.CorpusCacheBytes < 1 || l.CorpusCacheBytes > 1<<30 {
		return errors.New("invalid storage limits")
	}
	return nil
}
