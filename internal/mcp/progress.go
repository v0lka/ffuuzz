package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strconv"
	"time"

	sdk "github.com/modelcontextprotocol/go-sdk/mcp"

	"ffuuzz/internal/operations"
)

// Observe existing work while this request is active; reconnect by watching its ID.
func (s *Server) progressTools() {
	addRequest(s, "watch_progress", "Observe existing operation, campaign (HTTP), grpc_campaign, crawl, or reproduction progress for 1–30 seconds (default 20). Set _meta.progressToken for notifications; progress counts observed changes, not percent. Repeat with the same kind/id after window_expired. An operation receipt may complete while its resource still runs. Cancellation ends observation only; use stop_campaign/stop_grpc_campaign/stop_crawl to stop work. For gRPC reproduction, observe its operation receipt.", true, func(ctx context.Context, req *sdk.CallToolRequest, in operations.ProgressInput) (any, error) {
		token, hasToken := req.Params.GetMeta()["progressToken"]
		var emit func(context.Context, operations.ProgressSnapshot) error
		if hasToken {
			key, err := progressTokenKey(token)
			if err != nil {
				return nil, err
			}
			if err := s.claimProgressToken(req.Session, key); err != nil {
				return nil, err
			}
			defer s.releaseProgressToken(req.Session, key)
			sequence := 0
			emit = func(ctx context.Context, snapshot operations.ProgressSnapshot) error {
				// Bound notification context; transport write deadlines cover stalled I/O.
				notifyCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
				sequence++
				return req.Session.NotifyProgress(notifyCtx, &sdk.ProgressNotificationParams{ProgressToken: token, Progress: float64(sequence), Message: progressMessage(snapshot)})
			}
		}
		return s.progressOps.WatchProgress(ctx, in, emit)
	})
}

// Bound token size and require exact JSON integers, including numeric zero.
func progressTokenKey(token any) (string, error) {
	invalid := operations.Fail("INVALID_PROGRESS_TOKEN", "progressToken must be a string of at most 128 bytes or a safe JSON integer", operations.KindInvalid)
	if text, ok := token.(string); ok {
		if len(text) > 128 {
			return "", invalid
		}
		return "string:" + text, nil
	}
	var number float64
	switch value := token.(type) {
	case float64:
		number = value
	case json.Number:
		var err error
		number, err = value.Float64()
		if err != nil {
			return "", invalid
		}
	default:
		return "", invalid
	}
	if math.IsNaN(number) || math.IsInf(number, 0) || math.Trunc(number) != number || math.Abs(number) > 9007199254740991 {
		return "", invalid
	}
	return "integer:" + strconv.FormatFloat(number+0, 'f', 0, 64), nil
}

// Tokens belong to one session; overlapping watchers cannot mix their streams.
func (s *Server) claimProgressToken(session *sdk.ServerSession, key string) error {
	s.progressMu.Lock()
	defer s.progressMu.Unlock()
	if s.progressTokens == nil {
		s.progressTokens = make(map[*sdk.ServerSession]map[string]bool)
	}
	if s.progressTokens[session][key] {
		return operations.Fail("PROGRESS_TOKEN_IN_USE", "progressToken is already active in this session", operations.KindConflict)
	}
	if s.progressTokens[session] == nil {
		s.progressTokens[session] = make(map[string]bool)
	}
	s.progressTokens[session][key] = true
	return nil
}

func (s *Server) releaseProgressToken(session *sdk.ServerSession, key string) {
	s.progressMu.Lock()
	defer s.progressMu.Unlock()
	delete(s.progressTokens[session], key)
	if len(s.progressTokens[session]) == 0 {
		delete(s.progressTokens, session)
	}
}

// Messages use only validated states and counters, never names, URLs or errors.
func progressMessage(snapshot operations.ProgressSnapshot) string {
	switch snapshot.Kind {
	case "grpc_campaign":
		return fmt.Sprintf("gRPC campaign %s; tests=%d; RPC calls=%d; call limit=%d; transport attempts=%d; messages sent=%d; received=%d; findings=%d", snapshot.Status, snapshot.TestsDone, snapshot.RPCCallsIssued, snapshot.RPCMaxCalls, snapshot.RPCAttempts, snapshot.RPCMessagesSent, snapshot.RPCMessagesRead, snapshot.Findings)
	case "campaign":
		return fmt.Sprintf("Campaign %s; tests=%d; HTTP attempts=%d; sent=%d; execution counters available=%t", snapshot.Status, snapshot.TestsDone, snapshot.RequestsAttempted, snapshot.RequestsSent, snapshot.ExecutionAvailable)
	case "crawl":
		return fmt.Sprintf("Crawl %s; discovered=%d; visited=%d; requests=%d; recorded=%d; errors=%d; partial=%t", snapshot.Status, snapshot.Discovered, snapshot.Visited, snapshot.RequestsAttempted, snapshot.Recorded, snapshot.Errors, snapshot.Partial)
	case "reproduction":
		return "Reproduction " + snapshot.Status
	default:
		return "Operation " + snapshot.Status + "; receipt only; inspect the resource separately"
	}
}
