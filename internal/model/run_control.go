package model

import "time"

// RunControl reserves cancellation before execution; its mutable fields have fixed size.
type RunControl struct {
	ID         string    `json:"id" db:"id"`
	Kind       string    `json:"kind" db:"kind"`
	ResourceID string    `json:"resource_id" db:"resource_id"`
	RunID      string    `json:"run_id" db:"run_id"`
	Requested  bool      `json:"requested" db:"cancel_requested"`
	Closed     bool      `json:"closed" db:"closed"`
	CreatedAt  time.Time `json:"created_at" db:"created_at"`
}
