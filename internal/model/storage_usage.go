package model

// Shared read projections serve CLI diagnostics and metrics without exposing SQL handles.
type StorageUsage struct {
	StorageBudgetUsage
	ControlOperations StorageBudgetUsage `db:"control_operations" json:"control_operations"`
	RunControls       struct {
		Rows    int64 `db:"used_rows" json:"rows"`
		MaxRows int64 `db:"max_rows" json:"max_rows"`
	} `db:"run_controls" json:"run_controls"`
}

type StorageBudgetUsage struct {
	Bytes    int64 `db:"used_bytes" json:"logical_bytes"`
	Rows     int64 `db:"used_rows" json:"rows"`
	MaxBytes int64 `db:"max_bytes" json:"max_logical_bytes"`
	MaxRows  int64 `db:"max_rows" json:"max_rows"`
}
