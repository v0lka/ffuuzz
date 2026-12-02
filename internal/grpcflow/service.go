// Package grpcflow owns native gRPC campaign and evidence lifecycles.
package grpcflow

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/model"
)

// Consumer-owned interfaces keep stores and network clients injected by CLI.
// Save atomically counts each newly inserted finding in its parent campaign.
// Repeating the same identity updates history without adding the counter again.
type History interface {
	Save(context.Context, model.GRPCObject) error
	Get(context.Context, string, string) (*model.GRPCObject, error)
	List(context.Context, string, string, int, int) ([]model.GRPCObject, error)
}
type Schemas interface {
	GetByID(context.Context, string) (*model.GRPCSchema, error)
}
type Replayer interface {
	Check(context.Context, *model.GRPCSchema, model.GRPCReplayInput) error
	Payloads(context.Context, *model.GRPCSchema, model.GRPCReplayInput) ([][]byte, error)
	Replay(context.Context, *model.GRPCSchema, model.GRPCReplayInput) (*model.GRPCReplayResult, error)
}
type Service struct {
	Build            *model.BuildInfo
	history          History
	schemas          Schemas
	replay           Replayer
	ctx              context.Context
	cancel           context.CancelCauseFunc
	completionCtx    context.Context
	cancelCompletion context.CancelFunc
	mu               sync.Mutex
	jobs             map[string]context.CancelCauseFunc
	closed           bool
	wg               sync.WaitGroup
	closeOnce        sync.Once
	done             chan struct{}
	closeErr         error
	OnError          func(error)
}

func New(history History, schemas Schemas, replay Replayer) *Service {
	ctx, cancel := context.WithCancelCause(context.Background())
	completionCtx, cancelCompletion := context.WithCancel(context.Background())
	return &Service{history: history, schemas: schemas, replay: replay, ctx: ctx, cancel: cancel,
		completionCtx: completionCtx, cancelCompletion: cancelCompletion,
		jobs: map[string]context.CancelCauseFunc{}, done: make(chan struct{})}
}

func (s *Service) save(ctx context.Context, kind, id, parent, status string, created time.Time, value any) error {
	row, err := historyObject(kind, id, parent, status, created, value)
	if err != nil {
		return err
	}
	return s.history.Save(ctx, row)
}

// Freeze encoded history before storage so completion retries publish identical bytes.
func historyObject(kind, id, parent, status string, created time.Time, value any) (model.GRPCObject, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return model.GRPCObject{}, err
	}
	// Reserve space for terminal status even if other work fills the global quota.
	if kind == "campaign" && status == "RUNNING" {
		var document map[string]any
		if err := json.Unmarshal(data, &document); err != nil {
			return model.GRPCObject{}, err
		}
		document["_reserve"] = strings.Repeat(" ", 1024)
		data, err = json.Marshal(document)
		if err != nil {
			return model.GRPCObject{}, err
		}
	}
	if len(data) > 16<<20 {
		return model.GRPCObject{}, model.ErrGRPCLimit
	}
	return model.GRPCObject{ID: id, Kind: kind, ParentID: parent, Status: status, CreatedAt: created, Data: data}, nil
}
func (s *Service) load(ctx context.Context, kind, id string, out any) error {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return model.ErrGRPCInput
	}
	o, err := s.history.Get(ctx, kind, parsed.String())
	if err != nil {
		return err
	}
	if o == nil {
		return model.ErrGRPCNotFound
	}
	return json.Unmarshal(o.Data, out)
}

// Raw recordings are private storage; boundary adapters expose redacted previews.
func (s *Service) Record(ctx context.Context, target string, result *model.GRPCReplayResult) (*model.GRPCRecording, error) {
	if result == nil {
		return nil, model.ErrGRPCInput
	}
	r := &model.GRPCRecording{ID: uuid.NewString(), CreatedAt: time.Now().UTC(), TargetURL: target, Exchange: result.Exchange, Incomplete: result.InputIncomplete || result.ResponseLimit || result.Exchange.StatusCode == 1 || result.Exchange.StatusCode == 4 || result.FailureCode == "RETRIES_DISABLED" || result.FailureCode == "INPUT_INTERRUPTED"}
	r.RequestCount = len(r.Exchange.Requests)
	r.ResponseCount = len(r.Exchange.Responses)
	for _, m := range r.Exchange.Requests {
		r.RequestBytes += len(m.Payload)
	}
	for _, m := range r.Exchange.Responses {
		r.ResponseBytes += len(m.Payload)
	}
	if err := s.save(ctx, "recording", r.ID, "", "", r.CreatedAt, r); err != nil {
		return nil, err
	}
	return r, nil
}
func (s *Service) Recording(ctx context.Context, id string) (*model.GRPCRecording, error) {
	var r model.GRPCRecording
	err := s.load(ctx, "recording", id, &r)
	return &r, err
}
func (s *Service) Campaign(ctx context.Context, id string) (*model.GRPCCampaign, error) {
	var r model.GRPCCampaign
	err := s.load(ctx, "campaign", id, &r)
	return &r, err
}
func (s *Service) Finding(ctx context.Context, id string) (*model.GRPCFinding, error) {
	var r model.GRPCFinding
	err := s.load(ctx, "finding", id, &r)
	return &r, err
}
func (s *Service) List(ctx context.Context, kind, parent string, limit, offset int) ([]model.GRPCObject, error) {
	if kind != "recording" && kind != "campaign" && kind != "finding" {
		return nil, model.ErrGRPCInput
	}
	if parent != "" {
		parsed, err := uuid.Parse(parent)
		if err != nil {
			return nil, model.ErrGRPCInput
		}
		parent = parsed.String()
	}
	if limit < 1 || limit > 50 || offset < 0 || offset > 1000000 {
		return nil, model.ErrGRPCLimit
	}
	return s.history.List(ctx, kind, parent, limit, offset)
}

// Recorded TLS keys are never retained; callers supply fresh trust material.
func FromRecording(r *model.GRPCRecording, tls model.GRPCReplayTLS) model.GRPCReplayInput {
	in := model.GRPCReplayInput{SchemaID: r.Exchange.SchemaID, TargetURL: r.TargetURL, Method: r.Exchange.Method, TLS: tls, Metadata: map[string][]string{}, Stream: r.Exchange.ClientStreaming || r.Exchange.ServerStreaming || len(r.Exchange.Requests) != 1}
	in.Messages = []model.GRPCMessageInput{}
	for key, values := range r.Exchange.RequestMetadata {
		for _, value := range values {
			if len(key) > 4 && key[len(key)-4:] == "-bin" {
				in.Metadata[key] = append(in.Metadata[key], base64.StdEncoding.EncodeToString(value))
			} else {
				in.Metadata[key] = append(in.Metadata[key], string(value))
			}
		}
	}
	for _, m := range r.Exchange.Requests {
		v := base64.StdEncoding.EncodeToString(m.Payload)
		in.Messages = append(in.Messages, model.GRPCMessageInput{PayloadB64: &v})
	}
	if !in.Stream && len(in.Messages) == 1 {
		in.PayloadB64 = in.Messages[0].PayloadB64
		in.Messages = nil
	}
	return in
}

func normalize(in *model.GRPCCampaignInput) error {
	if in.MaxTests == 0 {
		in.MaxTests = 100
	}
	if in.MaxRPCs == 0 {
		in.MaxRPCs = 1000
	}
	if in.DurationSec == 0 {
		in.DurationSec = 300
	}
	if in.RPS == 0 {
		in.RPS = 10
	}
	if in.ConfirmRuns == 0 {
		in.ConfirmRuns = 3
	}
	if in.MaxTests < 1 || in.MaxTests > 1000 || in.MaxRPCs < 3 || in.MaxRPCs > 10000 || in.DurationSec < 1 || in.DurationSec > 600 || in.RPS < 1 || in.RPS > 1000 || in.ConfirmRuns < 3 || in.ConfirmRuns > 10 {
		return model.ErrGRPCLimit
	}
	return nil
}
func (s *Service) prepare(ctx context.Context, in model.GRPCCampaignInput) (*model.GRPCSchema, model.GRPCCampaignInput, [][]byte, error) {
	if err := normalize(&in); err != nil {
		return nil, in, nil, err
	}
	if err := validateOperators(in.Operators); err != nil {
		return nil, in, nil, err
	}
	// Own nested slices and maps before handing the configuration to a worker.
	encoded, err := json.Marshal(in)
	if err != nil {
		return nil, in, nil, err
	}
	// Decode into a fresh value; reusing in would overwrite the caller's slice storage.
	var owned model.GRPCCampaignInput
	if err = json.Unmarshal(encoded, &owned); err != nil {
		return nil, in, nil, err
	}
	in = owned
	if in.RecordingID != "" {
		// Freeze a canonical source identity alongside the resolved request.
		parsed, err := uuid.Parse(in.RecordingID)
		if err != nil {
			return nil, in, nil, model.ErrGRPCInput
		}
		in.RecordingID = parsed.String()
		record, err := s.Recording(ctx, in.RecordingID)
		if err != nil {
			return nil, in, nil, err
		}
		if record.Incomplete {
			return nil, in, nil, model.ErrGRPCInput
		}
		request := FromRecording(record, in.Request.TLS)
		if in.Request.SchemaID != "" {
			request.SchemaID = in.Request.SchemaID
		}
		if in.Request.TargetURL != "" {
			request.TargetURL = in.Request.TargetURL
		}
		if in.Request.TimeoutMs != 0 {
			request.TimeoutMs = in.Request.TimeoutMs
		}
		in.Request = request
	}
	parsed, err := uuid.Parse(in.Request.SchemaID)
	if err != nil {
		return nil, in, nil, model.ErrGRPCInput
	}
	in.Request.SchemaID = parsed.String()
	schema, err := s.schemas.GetByID(ctx, in.Request.SchemaID)
	if err != nil {
		return nil, in, nil, err
	}
	if schema == nil {
		return nil, in, nil, model.ErrGRPCSchema
	}
	payloads, err := s.replay.Payloads(ctx, schema, in.Request)
	if err != nil {
		return nil, in, nil, err
	}
	if len(payloads) == 0 {
		return nil, in, nil, model.ErrGRPCInput
	}
	return schema, in, payloads, nil
}

// Check prepares without claiming a request key or scheduling network work.
func (s *Service) Check(ctx context.Context, in model.GRPCCampaignInput) error {
	_, _, _, err := s.prepare(ctx, in)
	return err
}
func (s *Service) Start(ctx context.Context, in model.GRPCCampaignInput) (*model.GRPCCampaign, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Reserve capacity and shutdown ownership before preparation or storage can block.
	id := uuid.NewString()
	jobCtx, cancelCause := context.WithCancelCause(s.ctx)
	cancel := func() { cancelCause(nil) }
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		cancel()
		return nil, model.ErrGRPCUnavailable
	}
	if len(s.jobs) >= 4 {
		s.mu.Unlock()
		cancel()
		return nil, model.ErrResourceLimit
	}
	s.jobs[id] = cancelCause
	s.wg.Add(1)
	s.mu.Unlock()
	accepted := false
	finish := func() {
		cancel()
		s.mu.Lock()
		delete(s.jobs, id)
		s.mu.Unlock()
		s.wg.Done()
	}
	defer func() {
		if !accepted {
			finish()
		}
	}()

	// Preparation follows both caller cancellation and explicit stop/shutdown.
	prepareCtx, cancelPrepare := context.WithCancelCause(ctx)
	stopPrepare := context.AfterFunc(jobCtx, func() { cancelPrepare(context.Cause(jobCtx)) })
	defer func() { stopPrepare(); cancelPrepare(nil) }()
	schema, in, payloads, err := s.prepare(prepareCtx, in)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	r := &model.GRPCCampaign{ID: id, SchemaID: schema.ID, Method: in.Request.Method, Status: "RUNNING", CreatedAt: now, UpdatedAt: now, StartedAt: &now, MaxRPCs: in.MaxRPCs,
		Run: runManifest(id, schema, in, payloads)}
	r.Run.Build = model.CopyBuildInfo(s.Build)
	if err := s.save(prepareCtx, "campaign", r.ID, "", r.Status, r.CreatedAt, r); err != nil {
		// Quota rejection is definite; other write errors can hide a committed RUNNING row.
		if !errors.Is(err, model.ErrStorageLimit) {
			stoppedCtx := prepareCtx
			if jobCtx.Err() != nil {
				stoppedCtx = jobCtx
			}
			s.finishStartup(stoppedCtx, r)
		}
		return nil, err
	}

	// A late commit after stop must publish a terminal receipt without sending RPCs.
	s.mu.Lock()
	stopped := s.closed || jobCtx.Err() != nil || ctx.Err() != nil
	if !stopped {
		accepted = true
	}
	s.mu.Unlock()
	if stopped {
		// Prefer the runtime cause even if its cancellation callback has not run yet.
		stoppedCtx := prepareCtx
		if jobCtx.Err() != nil {
			stoppedCtx = jobCtx
		}
		s.finishStartup(stoppedCtx, r)
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, context.Canceled
	}
	// Accepted execution owns its lifetime independently of the original caller.
	job, cancelJob := context.WithTimeout(jobCtx, time.Duration(in.DurationSec)*time.Second)
	// Return an owned snapshot so callers cannot mutate the worker's manifest.
	copy := *r
	startedAt := *r.StartedAt
	copy.StartedAt = &startedAt
	manifest := *r.Run
	manifest.Build = model.CopyBuildInfo(r.Run.Build)
	manifest.Operators = append([]string(nil), r.Run.Operators...)
	copy.Run = &manifest
	go func() {
		defer finish()
		defer cancelJob()
		s.run(job, schema, in, payloads, r)
	}()
	return &copy, nil
}

// Startup writes may have committed before cancellation reached the store.
func (s *Service) finishStartup(ctx context.Context, campaign *model.GRPCCampaign) {
	campaign.Status = "FAILED"
	campaign.CompletionReason = model.RunStartupFailed
	campaign.ErrorCode = "GRPC_CAMPAIGN_FAILED"
	if ctx.Err() != nil {
		campaign.Status = "STOPPED"
		campaign.CompletionReason = model.RunInterruptionReason(ctx)
		campaign.ErrorCode = ""
	}
	campaign.UpdatedAt = time.Now().UTC()
	campaign.FinishedAt = &campaign.UpdatedAt
	_ = s.complete("campaign", campaign.ID, "", campaign.Status, campaign.CreatedAt, campaign)
}

func (s *Service) Stop(ctx context.Context, id string) (*model.GRPCCampaign, error) {
	parsed, err := uuid.Parse(id)
	if err != nil {
		return nil, model.ErrGRPCInput
	}
	id = parsed.String()
	s.mu.Lock()
	cancel := s.jobs[id]
	if cancel != nil {
		cancel(model.ErrRunUserStopped)
	}
	s.mu.Unlock()
	return s.Campaign(ctx, id)
}
func (s *Service) Close(ctx context.Context) error {
	s.mu.Lock()
	s.closed = true
	s.cancel(model.ErrRunRuntimeShutdown)
	s.closeOnce.Do(func() {
		// Caller cancellation only bounds waiting; the service owns its drain budget.
		drain, cancel := boundedContext()
		stop := context.AfterFunc(drain, s.cancelCompletion)
		go func() {
			s.wg.Wait()
			s.closeErr = drain.Err()
			stop()
			cancel()
			s.cancelCompletion()
			close(s.done)
		}()
	})
	s.mu.Unlock()
	select {
	case <-s.done:
		return s.closeErr
	case <-ctx.Done():
		return ctx.Err()
	}
}

// DatabaseDrainDone closes when final writes finish or their completion budget expires.
func (s *Service) DatabaseDrainDone() <-chan struct{} { return s.completionCtx.Done() }

// Independent evidence writes remain bounded even after the caller stops work.
func boundedContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), 5*time.Second)
}
