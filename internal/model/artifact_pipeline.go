package model

import "errors"

// Limits include the file currently being published, not just queued files.
// Encoding and payloads held by blocked producers are separate worker memory.
type ArtifactPipelineConfig struct {
	Enabled bool  `json:"enabled"`
	Files   int   `json:"files"`
	Bytes   int64 `json:"bytes"`
}

func DefaultArtifactPipelineConfig() ArtifactPipelineConfig {
	// Opt in until representative measurements justify the extra memory and
	// scheduling. Durable filesystem IO can remain the campaign bottleneck.
	return ArtifactPipelineConfig{Enabled: false, Files: 16, Bytes: 16 << 20}
}

func (c ArtifactPipelineConfig) Validate() error {
	// The byte floor accommodates the existing 16 MiB per-artifact ceiling;
	// no oversize exception can bypass the pipeline's own admission budget.
	if c.Files < 1 || c.Files > 1024 || c.Bytes < 16<<20 || c.Bytes > 1<<30 {
		return errors.New("artifact pipeline requires files 1..1024 and bytes 16 MiB..1 GiB")
	}
	return nil
}

type ArtifactPipelineStats struct {
	Available        bool  `json:"available"`
	Closed           bool  `json:"closed"`
	LimitFiles       int   `json:"limit_files"`
	LimitBytes       int64 `json:"limit_bytes"`
	Accepted         int64 `json:"accepted"`
	Published        int64 `json:"published"`
	Failed           int64 `json:"failed"`
	Rejected         int64 `json:"rejected"`
	Pending          int   `json:"pending"`
	PendingBytes     int64 `json:"pending_bytes"`
	PeakPending      int   `json:"peak_pending"`
	PeakPendingBytes int64 `json:"peak_pending_bytes"`
	Waits            int64 `json:"waits"`
	Batches          int64 `json:"batches"`
	PeakBatch        int   `json:"peak_batch"`
}
