package operations

import (
	"context"
	"time"

	"ffuuzz/internal/operations/jobruntime"
)

// Two whole imports may retain source bytes and parsed models across all formats.
// Admission precedes upload decoding and persists through the final storage write.
func (s *RecordingService) BeginRecordingImport(ctx context.Context) (context.Context, func(), error) {
	ctx, finish, err := s.coordinator.Tasks.Begin(ctx, "recording_import", 2, 2*time.Minute)
	if err != nil {
		return nil, nil, jobruntime.TaskError(err, Fail("UNAVAILABLE", "service is shutting down", KindUnavailable), Fail("BUSY", "import capacity reached", KindBusy))
	}
	return ctx, finish, nil
}

// Accepted imports own their lease; caller cancellation only ends observation.
func (s *RecordingService) SubmitRecordingImport(ctx context.Context, key string, args any, in ImportInput) (*Operation, error) {
	if old, err := s.coordinator.LookupRequest(ctx, key, "import_recordings", args); err != nil || old != nil {
		return old, err
	}
	if len(in.Data) == 0 || len(in.Data) > MaxImportBytes {
		return nil, Fail("BODY_TOO_LARGE", "import must contain 1 byte to 10 MiB", KindTooLarge)
	}
	lease, finish, err := s.BeginRecordingImport(context.WithoutCancel(ctx))
	if err != nil {
		return nil, err
	}
	return s.coordinator.SubmitForResource(ctx, key, "import_recordings", args, "", "", func(job context.Context) (string, any, error) {
		// Both runtime shutdown and the accepted operation deadline stop parsing/persistence.
		work, cancel := context.WithCancel(job)
		stop := context.AfterFunc(lease, cancel)
		defer func() { stop(); cancel() }()
		rows, meta, err := PrepareImportContext(work, in)
		if err != nil {
			return "", nil, err
		}
		result, err := s.ImportPrepared(work, rows, meta)
		truncated := len(result.SessionIDs) > 50 || len(result.SkippedSessionIDs) > 50
		result.SessionIDs = result.SessionIDs[:min(50, len(result.SessionIDs))]
		result.SkippedSessionIDs = result.SkippedSessionIDs[:min(50, len(result.SkippedSessionIDs))]
		return "", map[string]any{"import": result, "ids_truncated": truncated}, err
	}, finish)
}
