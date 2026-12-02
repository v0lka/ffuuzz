package grpcflow

import (
	"context"
	"encoding/base64"
	"errors"
	"strconv"
	"time"

	"github.com/google/uuid"

	grpcanomaly "ffuuzz/internal/anomaly/grpc"
	"ffuuzz/internal/model"
	grpcmutate "ffuuzz/internal/mutate/grpc"
)

func validateOperators(operators []string) error {
	if len(operators) > len(grpcmutate.Operators) {
		return model.ErrGRPCLimit
	}
	seen := map[string]bool{}
	for _, op := range operators {
		valid := false
		for _, known := range grpcmutate.Operators {
			if op == known {
				valid = true
			}
		}
		if !valid || seen[op] {
			return model.ErrGRPCInput
		}
		seen[op] = true
	}
	return nil
}

// Canonical binary seeds keep confirmation independent of JSON formatting.
func binaryInput(base model.GRPCReplayInput, payloads [][]byte) model.GRPCReplayInput {
	in := base
	in.RequestJSON = ""
	in.PayloadB64 = nil
	in.Messages = nil
	for _, payload := range payloads {
		value := base64.StdEncoding.EncodeToString(payload)
		in.Messages = append(in.Messages, model.GRPCMessageInput{PayloadB64: &value})
	}
	if !in.Stream && len(in.Messages) == 1 {
		in.PayloadB64 = in.Messages[0].PayloadB64
		in.Messages = nil
	}
	return in
}
func addStats(to *model.GRPCReplayStats, from model.GRPCReplayStats) {
	to.Attempts += from.Attempts
	to.HeadersSent += from.HeadersSent
	to.MessagesSent += from.MessagesSent
	to.HeadersReceived += from.HeadersReceived
	to.MessagesReceived += from.MessagesReceived
	to.RetriesRejected += from.RetriesRejected
}

func (s *Service) run(ctx context.Context, schema *model.GRPCSchema, in model.GRPCCampaignInput, payloads [][]byte, campaign *model.GRPCCampaign) {
	var finalErr error
	reason := model.RunTestLimit
	// Only this local budget sentinel means the campaign intentionally exhausted RPCs.
	rpcBudget := errors.New("campaign RPC budget exhausted")
	failed := func(err error) {
		if errors.Is(err, rpcBudget) {
			reason = model.RunRequestLimit
		} else {
			finalErr = err
		}
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			finalErr = model.ErrGRPCInput
		}
		campaign.Status = "FINISHED"
		campaign.CompletionReason = reason
		if finalErr != nil && (ctx.Err() == nil || !errors.Is(finalErr, ctx.Err())) {
			campaign.Status = "FAILED"
			campaign.CompletionReason = model.RunExecutionFailed
			campaign.ErrorCode = "GRPC_CAMPAIGN_FAILED"
			if errors.Is(finalErr, model.ErrStorageLimit) {
				campaign.ErrorCode = "STORAGE_LIMIT"
				campaign.CompletionReason = model.RunStorageLimit
			}
		} else if ctx.Err() != nil {
			campaign.CompletionReason = model.RunInterruptionReason(ctx)
			if campaign.CompletionReason != model.RunDurationLimit {
				campaign.Status = "STOPPED"
			}
		}
		campaign.UpdatedAt = time.Now().UTC()
		campaign.FinishedAt = &campaign.UpdatedAt
		// Keep the campaign slot until its frozen terminal result is acknowledged.
		_ = s.complete("campaign", campaign.ID, "", campaign.Status, campaign.CreatedAt, campaign)
	}()
	operators := in.Operators
	if len(operators) == 0 {
		operators = grpcmutate.Operators
	}
	control := binaryInput(in.Request, payloads)
	next := time.Time{}
	seen := map[string]bool{}
	call := func(request model.GRPCReplayInput) (*model.GRPCReplayResult, error) {
		if campaign.CallsIssued >= in.MaxRPCs {
			return nil, rpcBudget
		}
		if wait := time.Until(next); wait > 0 {
			timer := time.NewTimer(wait)
			defer timer.Stop()
			select {
			case <-timer.C:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		campaign.CallsIssued++
		result, err := s.replay.Replay(ctx, schema, request)
		next = time.Now().Add(time.Second / time.Duration(in.RPS))
		if result != nil {
			addStats(&campaign.Stats, result.Stats)
		}
		campaign.UpdatedAt = time.Now().UTC()
		if saveErr := s.save(ctx, "campaign", campaign.ID, "", campaign.Status, campaign.CreatedAt, campaign); saveErr != nil {
			return nil, saveErr
		}
		return result, err
	}
	for test := 0; test < in.MaxTests && ctx.Err() == nil; test++ {
		campaign.Tests++
		position := test % len(payloads)
		operator := operators[(test/len(payloads))%len(operators)]
		mutation, err := grpcmutate.Generate(schema, in.Request.Method, payloads[position], operator, in.Seed+int64(test))
		if errors.Is(err, grpcmutate.ErrNotApplicable) {
			continue
		}
		if err != nil {
			finalErr = err
			return
		}
		mutated := append([][]byte(nil), payloads...)
		mutated[position] = mutation.Payload
		candidate := binaryInput(in.Request, mutated)
		// Reject local size expansion before spending any control RPCs.
		if err := s.replay.Check(ctx, schema, candidate); err != nil {
			if errors.Is(err, model.ErrGRPCLimit) {
				continue
			}
			finalErr = err
			return
		}
		before, err := call(control)
		if err != nil {
			failed(err)
			return
		}
		result, err := call(candidate)
		if err != nil {
			failed(err)
			return
		}
		after, err := call(control)
		if err != nil {
			failed(err)
			return
		}
		for _, criterion := range grpcanomaly.Detect(before, result) {
			if !grpcanomaly.Matches(criterion, after, result) {
				continue
			}
			key := criterion.Kind + ":" + strconv.Itoa(int(criterion.StatusCode)) + ":" + criterion.MetadataKey + ":" + criterion.ValueDigest + ":" + mutation.Operator + ":" + mutation.Field
			if seen[key] {
				continue
			}
			matched := 0
			completed := 0
			for run := 0; run < in.ConfirmRuns; run++ {
				b, err := call(control)
				if err != nil {
					failed(err)
					return
				}
				v, err := call(candidate)
				if err != nil {
					failed(err)
					return
				}
				a, err := call(control)
				if err != nil {
					failed(err)
					return
				}
				completed++
				if grpcanomaly.Matches(criterion, b, v) && grpcanomaly.Matches(criterion, a, v) {
					matched++
				}
			}
			// Partial runs and cancellation never publish a confirmed finding.
			if ctx.Err() != nil || completed != in.ConfirmRuns || matched <= in.ConfirmRuns/2 {
				continue
			}
			finding := model.GRPCFinding{ID: uuid.NewString(), CampaignID: campaign.ID, SchemaID: schema.ID, Method: in.Request.Method, CreatedAt: time.Now().UTC(), Criterion: criterion, Operator: mutation.Operator, Field: mutation.Field, Confirmed: true, Runs: completed, Matched: matched, Control: control, Candidate: candidate, Evidence: result.Exchange}
			finding.Evidence, finding.EvidenceTruncated = boundedEvidence(result.Exchange)
			finding.Control.TLS = model.GRPCReplayTLS{}
			finding.Candidate.TLS = model.GRPCReplayTLS{}
			if err := s.complete("finding", finding.ID, campaign.ID, "CONFIRMED", finding.CreatedAt, finding); err != nil {
				finalErr = err
				return
			}
			// Failed confirmation must not suppress another payload with the same criterion.
			seen[key] = true
			campaign.Findings++
		}
	}
}

// Seed bytes already live in Candidate; retain at most 256 KiB of response evidence.
func boundedEvidence(in model.GRPCExchange) (model.GRPCExchange, bool) {
	out := in
	truncated := len(in.Requests) > 0
	out.Requests = nil
	out.Responses = nil
	remaining := 256 << 10
	for _, message := range in.Responses {
		if remaining == 0 {
			truncated = true
			break
		}
		if len(message.Payload) > remaining {
			message.Payload = message.Payload[:remaining]
			message.Truncated = true
			truncated = true
		}
		remaining -= len(message.Payload)
		out.Responses = append(out.Responses, message)
	}
	return out, truncated
}

// Reproduction uses the same criterion, controls and seed bytes, with fresh TLS.
func (s *Service) Reproduce(ctx context.Context, id string, tls model.GRPCReplayTLS) (ok bool, err error) {
	// Equivalent UUID spellings must share execution and completion ownership.
	parsed, err := uuid.Parse(id)
	if err != nil {
		return false, model.ErrGRPCInput
	}
	id = parsed.String()
	// Serialize reproductions of one finding and let shutdown cancel active RPCs.
	s.mu.Lock()
	key := "reproduce:" + id
	if s.closed {
		s.mu.Unlock()
		return false, model.ErrGRPCUnavailable
	}
	if s.jobs[key] != nil || len(s.jobs) >= 4 {
		s.mu.Unlock()
		return false, model.ErrResourceLimit
	}
	job, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	s.jobs[key] = func(error) { cancel() }
	s.wg.Add(1)
	s.mu.Unlock()
	defer func() {
		cancel()
		stop()
		s.mu.Lock()
		delete(s.jobs, key)
		s.mu.Unlock()
		s.wg.Done()
	}()
	ctx = job
	finding, err := s.Finding(ctx, id)
	if err != nil {
		return false, err
	}
	schema, err := s.schemas.GetByID(ctx, finding.SchemaID)
	if err != nil {
		return false, err
	}
	if schema == nil {
		return false, model.ErrGRPCSchema
	}
	control, candidate := finding.Control, finding.Candidate
	control.TLS = tls
	candidate.TLS = tls
	matched := 0
	// Reproduction has its own counters and never overwrites campaign accounting.
	stats := model.GRPCReplayStats{}
	calls := 0
	// This version belongs to the attempt; call counts may decrease on failure.
	finding.ReproductionRevision++
	finding.Reproduced = nil
	defer func() {
		finding.ReproductionStats = stats
		finding.ReproductionCalls = calls
		// Retain this finding's reproduction lock while persisting its final measurements.
		if saveErr := s.complete("finding", finding.ID, finding.CampaignID, "CONFIRMED", finding.CreatedAt, finding); saveErr != nil {
			err = errors.Join(err, saveErr)
		}
	}()
	call := func(in model.GRPCReplayInput) (*model.GRPCReplayResult, error) {
		calls++
		r, err := s.replay.Replay(ctx, schema, in)
		if r != nil {
			addStats(&stats, r.Stats)
		}
		return r, err
	}
	for range 3 {
		b, err := call(control)
		if err != nil {
			return false, err
		}
		v, err := call(candidate)
		if err != nil {
			return false, err
		}
		a, err := call(control)
		if err != nil {
			return false, err
		}
		if grpcanomaly.Matches(finding.Criterion, b, v) && grpcanomaly.Matches(finding.Criterion, a, v) {
			matched++
		}
	}
	ok = matched > 1
	finding.Reproduced = &ok
	return ok, nil
}
