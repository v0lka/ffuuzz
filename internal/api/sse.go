package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"ffuuzz/internal/model"
)

// streamCampaignStats implements GET /api/v1/campaigns/:id/stream as an SSE endpoint.
func (s *Server) streamCampaignStats(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}

	// Bound observers independently of campaign execution and connection lifetime.
	select {
	case s.streamSlots <- struct{}{}:
		defer func() { <-s.streamSlots }()
	default:
		errorResponse(c, http.StatusTooManyRequests, "OBSERVER_LIMIT", "too many statistics observers")
		return
	}

	// Server shutdown releases this observer without canceling the campaign.
	ctx, cancel := context.WithCancel(c.Request.Context())
	stop := context.AfterFunc(s.streamCtx, cancel)
	defer stop()
	defer cancel()
	// Do not leave a stream deadline on a connection reused for another request.
	defer func() { _ = sseController(c.Writer).SetWriteDeadline(time.Time{}) }()
	c.Request = c.Request.WithContext(ctx)

	// Bound preflight without limiting the stream lifetime.
	read, finishRead := context.WithTimeout(ctx, 2*time.Second)
	campaign := s.requireCampaign(c, read, id, "GET_FAILED")
	finishRead()
	if campaign == nil {
		return
	}

	// Set SSE headers.
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no") // disable nginx buffering
	c.Status(http.StatusOK)
	if s.flushSSE(c) != nil {
		return
	}

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	// Send an initial event immediately.
	if done := s.sendStatsEvent(c, id); done {
		return
	}

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if done := s.sendStatsEvent(c, id); done {
				return
			}
		}
	}
}

// sendStatsEvent fetches current stats and writes a single SSE data frame.
// Returns true if the stream should end (terminal campaign status or write error).
func (s *Server) sendStatsEvent(c *gin.Context, campaignID string) bool {
	read, cancel := context.WithTimeout(c.Request.Context(), 2*time.Second)
	defer cancel()
	stats, err := s.buildCampaignStats(read, campaignID)
	if err != nil {
		s.logger.Warn().Err(err).Str("campaign_id", campaignID).Msg("sse: failed to build stats")
		return false // non-fatal, try again on next tick
	}
	if stats == nil {
		return true // campaign deleted
	}

	data, err := json.Marshal(stats)
	if err != nil {
		s.logger.Warn().Err(err).Msg("sse: marshal error")
		return false
	}

	terminal := isTerminalStatus(stats.Status)

	// Each frame has its own budget; the stream itself can remain open.
	controller := sseController(c.Writer)
	if err := controller.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return true
	}
	frame := "data: %s\n\n"
	if terminal {
		frame = "event: done\ndata: %s\n\n"
	}
	if _, err := fmt.Fprintf(c.Writer, frame, data); err != nil {
		return true
	}
	return s.flushSSE(c) != nil || terminal
}

// ResponseController unwraps Gin and reports flush failures, including disconnects.
func (s *Server) flushSSE(c *gin.Context) error {
	controller := sseController(c.Writer)
	if err := controller.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	c.Writer.WriteHeaderNow()
	return controller.Flush()
}

func isTerminalStatus(s model.CampaignStatus) bool { return s.Terminal() }

// Gin's Flush discards errors; control its underlying writer directly.
func sseController(writer http.ResponseWriter) *http.ResponseController {
	if wrapped, ok := writer.(interface{ Unwrap() http.ResponseWriter }); ok {
		writer = wrapped.Unwrap()
	}
	return http.NewResponseController(writer)
}
