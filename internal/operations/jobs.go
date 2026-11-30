package operations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/jobruntime"
)

// Type aliases preserve REST, MCP and storage ports while execution lives separately.
type Operation = jobruntime.Operation
type Ledger = jobruntime.Ledger
type DurableLedger = jobruntime.DurableLedger
type MemoryLedger = jobruntime.MemoryLedger

func NewMemoryLedger() *MemoryLedger { return jobruntime.NewMemoryLedger() }

// The application interprets commands; the embedded runtime owns their execution.
type coordinator struct {
	*jobruntime.Coordinator
	ledger            Ledger
	runControls       RunControls
	cancelRun         func(model.RunControl)
	onBackgroundError func(error)
}

func newCoordinator(cfg Config) *coordinator {
	c := &coordinator{
		Coordinator: jobruntime.New(jobruntime.Config{
			Ledger: cfg.Ledger, EncodeResult: SanitizeJSON, OnBackgroundError: cfg.OnBackgroundError,
		}),
		ledger: cfg.Ledger, runControls: cfg.RunControls, cancelRun: cfg.CancelRun,
		onBackgroundError: cfg.OnBackgroundError,
	}
	if c.runControls != nil {
		_ = c.Tasks.Start("run_stop_reconcile", "runtime", 1, time.Time{}, c.reconcileRunStops)
	}
	return c
}

// Freeze the original argument encoding before interpreting command-specific identities.
func newOperation(key, kind string, args any) (Operation, error) {
	if key == "" || len(key) > 128 {
		return Operation{}, Fail("INVALID_REQUEST_KEY", "request_key must contain 1–128 bytes", KindInvalid)
	}
	encoded, err := json.Marshal(args)
	if err != nil {
		return Operation{}, Fail("INVALID_ARGUMENTS", "arguments cannot be encoded", KindInvalid)
	}
	if len(encoded) > MaxImportBytes+(64<<10) {
		return Operation{}, Fail("BODY_TOO_LARGE", "operation arguments exceed the import limit", KindTooLarge)
	}
	fingerprint := sha256.Sum256(append([]byte(kind+"\x00"), encoded...))
	kh := sha256.Sum256([]byte(key))
	now := time.Now().UTC()
	// Resource identity is known before lifecycle effects; inputs and credentials stay private.
	resourceID := ""
	switch kind {
	case "repeat_campaign_run", "start_campaign", "stop_campaign", "stop_grpc_campaign", "stop_crawl", "reproduce_finding":
		var target struct {
			CampaignID string `json:"campaign_id"`
			CrawlID    string `json:"crawl_id"`
			FindingID  string `json:"finding_id"`
		}
		if json.Unmarshal(encoded, &target) == nil {
			for _, candidate := range []string{target.CampaignID, target.CrawlID, target.FindingID} {
				if normalized, err := NormalizeID(candidate); err == nil {
					resourceID = normalized
					break
				}
			}
		}
	}
	// Accepted HTTP starts reserve their execution identity before preparation.
	id, runID := uuid.NewString(), ""
	if kind == "start_campaign" || kind == "repeat_campaign_run" {
		runID = id
	}
	return Operation{ID: id, RunID: runID, Kind: kind, KeyHash: hex.EncodeToString(kh[:]), Fingerprint: hex.EncodeToString(fingerprint[:]), Status: "QUEUED", ResourceID: resourceID, CreatedAt: now, UpdatedAt: now}, nil
}

// LookupRequest checks a retry before consulting resources that may have changed
// since acceptance. Claim still arbitrates concurrent first-time submissions.
func (s *coordinator) LookupRequest(ctx context.Context, key, kind string, args any) (*Operation, error) {
	spec, err := newOperation(key, kind, args)
	if err != nil {
		return nil, err
	}
	o, err := s.ledger.Lookup(ctx, spec.KeyHash)
	if err != nil || o == nil {
		return o, err
	}
	if o.Kind != spec.Kind || o.Fingerprint != spec.Fingerprint {
		return nil, Fail("IDEMPOTENCY_CONFLICT", "request key was already used with different arguments", KindConflict)
	}
	return o, nil
}

// Compatibility entry points describe commands before handing them to the generic runtime.
func (s *coordinator) Submit(ctx context.Context, key, kind string, args any, run func(context.Context) (string, error)) (*Operation, error) {
	return s.SubmitResult(ctx, key, kind, args, func(job context.Context) (string, any, error) {
		id, err := run(job)
		return id, nil, err
	})
}

func (s *coordinator) SubmitResult(ctx context.Context, key, kind string, args any, run func(context.Context) (string, any, error)) (*Operation, error) {
	return s.SubmitWithInterruption(ctx, key, kind, args, "", run)
}

func (s *coordinator) SubmitWithInterruption(ctx context.Context, key, kind string, args any, interruption string, run func(context.Context) (string, any, error)) (*Operation, error) {
	return s.SubmitForResource(ctx, key, kind, args, interruption, "", run)
}

func (s *coordinator) SubmitForResource(ctx context.Context, key, kind string, args any, interruption, resourceID string, run jobruntime.Effect, release ...func()) (*Operation, error) {
	// The application owns input cleanup until the runtime receives the submission.
	transferred := false
	defer func() {
		if !transferred && len(release) > 0 {
			release[0]()
		}
	}()
	o, err := newOperation(key, kind, args)
	if err != nil {
		return nil, err
	}
	if resourceID != "" {
		o.ResourceID = resourceID
	}
	in := jobruntime.Submission{Operation: o, Interruption: interruption}
	switch kind {
	case "stop_campaign", "stop_crawl", "stop_grpc_campaign":
		in.Control = true
	}
	if o.RunID != "" {
		in.Prepare = s.prepareCampaignRun
	}
	transferred = true
	return s.Coordinator.Submit(ctx, in, run, release...)
}

// A committed HTTP stop blocks queued preparation before the runtime publishes RUNNING.
func (s *coordinator) prepareCampaignRun(ctx context.Context, o Operation) (context.Context, error) {
	ctx = model.WithCampaignRunID(ctx, o.RunID)
	if s.runControls == nil {
		return ctx, nil
	}
	control, err := s.runControls.ForRun(ctx, "http", o.ResourceID, o.RunID)
	if err != nil || control == nil {
		if ctx.Err() != nil {
			return ctx, ctx.Err()
		}
		return ctx, Fail("STORAGE_UNAVAILABLE", "run control is unavailable", KindUnavailable)
	}
	if control.Requested || ctx.Err() != nil {
		return ctx, context.Canceled
	}
	return ctx, nil
}

func (s *coordinator) Operation(ctx context.Context, id string) (*Operation, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	o, err := s.ledger.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if o == nil && s.runControls != nil {
		r, readErr := s.runControls.Get(ctx, id)
		if readErr != nil {
			return nil, readErr
		}
		if r != nil {
			return stopReceipt(r), nil
		}
	}
	if o == nil {
		return nil, Fail("NOT_FOUND", "operation not found", KindNotFound)
	}
	return o, nil
}
