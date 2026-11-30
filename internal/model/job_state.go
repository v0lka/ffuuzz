package model

// JobState describes shared lifecycle rules, independent of a transport's spelling.
// A retry creates new work; a terminal job never becomes active again.
type JobState string

const (
	JobQueued      JobState = "queued"
	JobRunning     JobState = "running"
	JobCompleted   JobState = "completed"
	JobSucceeded   JobState = "succeeded"
	JobPartial     JobState = "partial"
	JobFailed      JobState = "failed"
	JobSkipped     JobState = "skipped"
	JobCancelled   JobState = "cancelled"
	JobInterrupted JobState = "interrupted"
)

func (s JobState) Active() bool { return s == JobQueued || s == JobRunning }

func (s JobState) Terminal() bool {
	switch s {
	case JobCompleted, JobSucceeded, JobPartial, JobFailed, JobSkipped, JobCancelled, JobInterrupted:
		return true
	}
	return false
}

func (s JobState) Valid() bool { return s.Active() || s.Terminal() }

func (s JobState) CanTransitionTo(next JobState) bool {
	return s.Active() && (next.Terminal() || s == JobQueued && next == JobRunning)
}
