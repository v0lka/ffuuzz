package operations

import (
	"context"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/jobruntime"
)

const maxProgressWatchers = 16

// ProgressInput identifies existing work; watching never creates or restarts it.
type ProgressInput struct {
	Kind        string `json:"kind" jsonschema:"operation, campaign, grpc_campaign, crawl, or reproduction"`
	ID          string `json:"id" jsonschema:"Existing operation, campaign, crawl, or finding UUID"`
	WaitSeconds int    `json:"wait_seconds,omitempty" jsonschema:"Observation window in seconds: 1 to 30; default 20"`
}

// ProgressSnapshot contains only allowlisted states and numeric counters.
// A terminal operation receipt says nothing about its resource's completion.
type ProgressSnapshot struct {
	Kind               string `json:"kind"`
	ID                 string `json:"id"`
	Status             string `json:"status"`
	Terminal           bool   `json:"terminal"`
	TestsDone          int64  `json:"tests_done,omitempty"`
	ExecutionAvailable bool   `json:"execution_available,omitempty"`
	RequestsAttempted  int64  `json:"requests_attempted,omitempty"`
	RequestsSent       int64  `json:"requests_sent,omitempty"`
	RPCCallsIssued     int    `json:"rpc_calls_issued,omitempty"`
	RPCMaxCalls        int    `json:"rpc_max_calls,omitempty"`
	RPCAttempts        int    `json:"rpc_attempts,omitempty"`
	RPCMessagesSent    int    `json:"rpc_messages_sent,omitempty"`
	RPCMessagesRead    int    `json:"rpc_messages_received,omitempty"`
	Findings           int    `json:"findings,omitempty"`
	Discovered         int    `json:"discovered,omitempty"`
	Visited            int    `json:"visited,omitempty"`
	Recorded           int    `json:"recorded,omitempty"`
	Errors             int    `json:"errors,omitempty"`
	Partial            bool   `json:"partial,omitempty"`
}

// WindowExpired ends observation only; the client may watch the same ID again.
type ProgressResult struct {
	Snapshot      ProgressSnapshot `json:"snapshot"`
	WindowExpired bool             `json:"window_expired"`
}

// WatchProgress coalesces changes at most once per second without an event log.
// Its request context belongs to the observer, never to the accepted job.
func (s *ProgressService) WatchProgress(ctx context.Context, in ProgressInput, emit func(context.Context, ProgressSnapshot) error) (ProgressResult, error) {
	var result ProgressResult
	id, err := NormalizeID(in.ID)
	if err != nil {
		return result, err
	}
	in.ID = id
	switch in.Kind {
	case "operation", "campaign", "grpc_campaign", "crawl", "reproduction":
	default:
		return result, Fail("INVALID_PROGRESS_KIND", "kind must be operation, campaign, grpc_campaign, crawl, or reproduction", KindInvalid)
	}
	if in.WaitSeconds == 0 {
		in.WaitSeconds = 20
	}
	if in.WaitSeconds < 1 || in.WaitSeconds > 30 {
		return result, Fail("INVALID_WAIT", "wait_seconds must be between 1 and 30", KindInvalid)
	}

	watchCtx, finish, err := s.coordinator.Tasks.Begin(ctx, "progress", maxProgressWatchers, time.Duration(in.WaitSeconds)*time.Second)
	if err != nil {
		return result, jobruntime.TaskError(err,
			Fail("UNAVAILABLE", "service is shutting down", KindUnavailable),
			Fail("BUSY", "progress observer limit reached; retry later", KindBusy))
	}
	defer finish()
	poll := time.NewTimer(time.Second)
	defer poll.Stop()
	for {
		if err := watchCtx.Err(); err != nil {
			return s.progressWindowResult(ctx, result, err)
		}
		snapshot, err := s.progressSnapshot(watchCtx, in)
		if err != nil {
			if watchCtx.Err() != nil {
				return s.progressWindowResult(ctx, result, watchCtx.Err())
			}
			return result, err
		}
		if snapshot != result.Snapshot {
			result.Snapshot = snapshot
			if emit != nil {
				if err := emit(watchCtx, snapshot); err != nil {
					if watchCtx.Err() != nil {
						return s.progressWindowResult(ctx, result, watchCtx.Err())
					}
					return result, err
				}
			}
		}
		if snapshot.Terminal {
			return result, nil
		}
		// Space observations after slow reads or writes; do not drain queued ticks.
		poll.Reset(time.Second)
		select {
		case <-watchCtx.Done():
			return s.progressWindowResult(ctx, result, watchCtx.Err())
		case <-poll.C:
		}
	}
}

// A normal window expiry returns the latest snapshot, not a failed job.
func (s *ProgressService) progressWindowResult(ctx context.Context, result ProgressResult, err error) (ProgressResult, error) {
	if ctx.Err() != nil {
		return result, ctx.Err()
	}
	if s.coordinator.Tasks.ProgressContext().Err() != nil {
		return result, Fail("UNAVAILABLE", "service is shutting down", KindUnavailable)
	}
	if err == context.DeadlineExceeded && result.Snapshot.ID != "" {
		result.WindowExpired = true
		return result, nil
	}
	return result, err
}

// Read one existing resource without loading artifacts, traffic or aggregate findings.
func (s *ProgressService) progressSnapshot(ctx context.Context, in ProgressInput) (ProgressSnapshot, error) {
	out := ProgressSnapshot{Kind: in.Kind, ID: in.ID}
	switch in.Kind {
	case "operation":
		o, err := s.coordinator.Operation(ctx, in.ID)
		if err != nil {
			return out, err
		}
		out.Status = o.Status
		out.Terminal = o.State().Terminal()
		if !o.State().Valid() {
			return out, Fail("INVALID_STATE", "operation progress is unavailable", KindUnprocessable)
		}
	case "campaign":
		c, err := s.campaigns.Campaign(ctx, in.ID)
		if err != nil {
			return out, err
		}
		out.Status = string(c.Status)
		out.Terminal = c.Status.Terminal()
		out.TestsDone = max(0, c.TestsDone)
		out.ExecutionAvailable = c.Execution.Available
		if c.Execution.Available {
			out.RequestsAttempted = max(0, c.Execution.RequestsAttempted)
			out.RequestsSent = max(0, c.Execution.RequestsSent)
		}
		if !c.Status.Valid() {
			return out, Fail("INVALID_STATE", "campaign progress is unavailable", KindUnprocessable)
		}
	case "grpc_campaign":
		// Observe native counters without loading findings or issuing any RPC.
		if s.cfg.GRPCFlow == nil {
			return out, Fail("UNAVAILABLE", "gRPC campaigns are unavailable", KindUnavailable)
		}
		c, err := s.cfg.GRPCFlow.Campaign(ctx, in.ID)
		if err != nil {
			return out, grpcReplayError(err)
		}
		if c == nil {
			return out, Fail("NOT_FOUND", "gRPC campaign not found", KindNotFound)
		}
		out.Status = c.Status
		if !progressState(out.Status, "RUNNING", "STOPPED", "FINISHED", "FAILED", "INTERRUPTED") {
			return out, Fail("INVALID_STATE", "gRPC campaign progress is unavailable", KindUnprocessable)
		}
		out.Terminal = out.Status != "RUNNING"
		out.TestsDone, out.Findings = int64(max(0, c.Tests)), max(0, c.Findings)
		out.RPCCallsIssued, out.RPCMaxCalls = max(0, c.CallsIssued), max(0, c.MaxRPCs)
		out.RPCAttempts = max(0, c.Stats.Attempts)
		out.RPCMessagesSent, out.RPCMessagesRead = max(0, c.Stats.MessagesSent), max(0, c.Stats.MessagesReceived)
	case "crawl":
		j, err := s.crawls.Crawl(ctx, in.ID)
		if err != nil {
			return out, err
		}
		out.Status = string(j.Status)
		out.Terminal = j.Status == model.CrawlStopped || j.Status == model.CrawlFinished || j.Status == model.CrawlFailed
		out.RequestsAttempted = int64(max(0, j.Stats.Requests))
		out.Discovered, out.Visited = max(0, j.Stats.Discovered), max(0, j.Stats.Visited)
		out.Recorded, out.Errors, out.Partial = max(0, j.Stats.Recorded), max(0, j.Stats.Errors), j.Partial
		if !progressState(out.Status, "QUEUED", "RUNNING", "STOPPING", "STOPPED", "FINISHED", "FAILED") {
			return out, Fail("INVALID_STATE", "crawl progress is unavailable", KindUnprocessable)
		}
	case "reproduction":
		f, err := s.findings.Finding(ctx, in.ID)
		if err != nil {
			return out, err
		}
		out.Status = f.ReproduceStatus
		if out.Status == "" {
			out.Status = string(model.ReproducePending)
		}
		out.Terminal = progressState(out.Status, "FAILED", "NOT_REPRODUCED", "CONFIRMED", "INCONCLUSIVE")
		if !progressState(out.Status, "PENDING", "ENQUEUED", "RUNNING", "FAILED", "NOT_REPRODUCED", "CONFIRMED", "INCONCLUSIVE") {
			return out, Fail("INVALID_STATE", "reproduction progress is unavailable", KindUnprocessable)
		}
	}
	return out, nil
}

func progressState(state string, allowed ...string) bool {
	for _, candidate := range allowed {
		if state == candidate {
			return true
		}
	}
	return false
}
