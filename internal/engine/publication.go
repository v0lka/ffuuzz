package engine

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/completion"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Publication can reconcile its own identity without changing triage state.
type findingWriter interface {
	GetByID(context.Context, string) (*model.Finding, error)
	CreateWithArtifact(context.Context, model.Finding, model.Artifact) error
}

// findingPublisher inserts metadata and its pending artifact receipt together.
type findingPublisher struct {
	campaignID   string
	findings     findingWriter
	findingBatch *findingBatcher
	completions  *completionQueue
}

// artifactMetadataWriter only records durable evidence receipts.
type artifactMetadataWriter interface {
	SetPublication(context.Context, model.Artifact) error
}

// artifactPublisher owns commit dependencies and cannot mutate or replay requests.
type artifactPublisher struct {
	campaignID     string
	artifactDir    string
	artifacts      artifactMetadataWriter
	artifactWriter func(context.Context, string, []byte) error
	completions    *completionQueue
	logger         zerolog.Logger
}

func (w *findingPublisher) createFinding(ctx context.Context, f model.Finding) (err error) {
	// Capacity belongs to accepted metadata until READY or FAILED is acknowledged.
	if w.completions != nil {
		key := "artifact:" + f.ID
		if err := w.completions.Reserve(ctx, key); err != nil {
			return err
		}
		defer func() {
			if err != nil && !w.completions.hasDraft(f.ID) {
				w.completions.ReleaseReservation(key)
			}
		}()
	}
	// Both paths acknowledge the same atomic finding and PENDING receipt pair.
	a := model.Artifact{ID: uuid.NewString(), FindingID: f.ID,
		FilePath: filepath.Join(w.campaignID, f.ID+".json"), CreatedAt: time.Now().UTC(), State: "PENDING"}
	if w.findingBatch != nil {
		return w.findingBatch.Submit(ctx, f, a)
	}
	return w.findings.CreateWithArtifact(ctx, f, a)
}

// WithArtifactWriter shares one filesystem budget across every campaign.
func WithArtifactWriter(write func(context.Context, string, []byte) error) EngineOption {
	return func(e *Engine) { e.artifactWriter = write }
}

// Used only with the opt-in publisher; single writes keep their original path.
func WithArtifactBatchWriter(write func([]artifactio.Publication) []error) EngineOption {
	return func(e *Engine) { e.artifactBatchWriter = write }
}

func (w *artifactPublisher) failArtifact(findingID string) {
	cleanup, done := context.WithTimeout(context.Background(), 3*time.Second)
	defer done()
	// Keep the failure receipt after the cleanup window expires; retry SQL only.
	receipt := model.Artifact{FindingID: findingID, State: "FAILED", ErrorCode: "WRITE_FAILED"}
	persist := func(ctx context.Context) error { return w.artifacts.SetPublication(ctx, receipt) }
	var err error
	if w.completions != nil {
		err = w.completions.Try(cleanup, "artifact:"+findingID, persist, nil)
	} else {
		err = completion.Retry(cleanup, persist, nil)
	}
	if err != nil {
		w.logger.Error().Msg("artifact failure receipt could not be saved")
	}
}

// File durability precedes READY for both synchronous and queued publication.
// The deadline was established before serialization/admission and remains in
// force during queue residence. Failure still leaves a recoverable receipt.
func (w *artifactPublisher) publishArtifact(ctx context.Context, findingID string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return w.completeArtifactPublication(ctx, findingID, data, err)
	}
	relPath := filepath.Join(w.campaignID, findingID+".json")
	writer := w.artifactWriter
	if writer == nil {
		writer = func(ctx context.Context, path string, data []byte) error {
			return artifactio.Write(ctx, w.artifactDir, path, data)
		}
	}
	return w.completeArtifactPublication(ctx, findingID, data, writer(ctx, relPath, data))
}

// No READY receipt is issued until the batch writer confirms directory and
// root durability. Different findings may share the filesystem commit only.
func (w *artifactPublisher) publishArtifactBatch(jobs []artifactJob, write func([]artifactio.Publication) []error) []error {
	items := make([]artifactio.Publication, len(jobs))
	cancels := make([]context.CancelFunc, len(jobs))
	for i, job := range jobs {
		ctx, cancel := context.WithDeadline(context.Background(), job.deadline)
		items[i] = artifactio.Publication{Context: ctx, Path: filepath.Join(w.campaignID, job.findingID+".json"), Data: job.data}
		cancels[i] = cancel
	}
	errs := write(items)
	if len(errs) != len(jobs) {
		errs = make([]error, len(jobs))
		for i := range errs {
			errs[i] = errors.New("invalid artifact batch result")
		}
	}
	for i, job := range jobs {
		errs[i] = w.completeArtifactPublication(items[i].Context, job.findingID, job.data, errs[i])
		cancels[i]()
	}
	return errs
}

func (w *artifactPublisher) completeArtifactPublication(ctx context.Context, findingID string, data []byte, writeErr error) error {
	if writeErr != nil {
		w.failArtifact(findingID)
		return writeErr
	}
	if err := ctx.Err(); err != nil {
		w.failArtifact(findingID)
		return err
	}
	// Once file durability is known, retain only its receipt and repeat SQL acknowledgement.
	receipt := model.Artifact{FindingID: findingID, FilePath: filepath.Join(w.campaignID, findingID+".json"), CreatedAt: time.Now().UTC(), State: "READY", SizeBytes: int64(len(data)), SHA256: artifactio.Digest(data)}
	persist := func(write context.Context) error { return w.artifacts.SetPublication(write, receipt) }
	if w.completions != nil {
		return w.completions.Try(ctx, "artifact:"+findingID, persist, nil)
	}
	return completion.Retry(ctx, persist, nil)
}

// Reconcile an uncertain insert by its chosen identity before retrying local SQL.
// A competing finding with the same signature never receives this draft's evidence.
func (w *findingPublisher) reconcileFinding(ctx context.Context, f model.Finding) error {
	known := func() (bool, error) {
		prior, err := w.findings.GetByID(ctx, f.ID)
		if err != nil || prior == nil {
			return false, err
		}
		if prior.CampaignID != f.CampaignID || prior.Signature != f.Signature || f.RunID != "" && prior.RunID != f.RunID {
			return false, errors.New("finding identity mismatch")
		}
		return true, nil
	}
	if exists, err := known(); err != nil || exists {
		return err
	}
	// The per-campaign batcher may already be drained; retries use the same atomic store port.
	retry := *w
	retry.findingBatch = nil
	err := retry.createFinding(ctx, f)
	if errors.Is(err, model.ErrDuplicateFinding) {
		if exists, readErr := known(); readErr != nil {
			return readErr
		} else if exists {
			return nil
		}
	}
	return err
}
