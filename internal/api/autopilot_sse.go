package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"github.com/gin-gonic/gin"
)

func (s *Server) streamAutopilotTask(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok || !s.requireAutopilot(c) {
		return
	}
	after, ok := autopilotCursor(c, true)
	if !ok {
		return
	}
	select {
	case s.streamSlots <- struct{}{}:
		defer func() { <-s.streamSlots }()
	default:
		errorResponse(c, http.StatusTooManyRequests, "OBSERVER_LIMIT", "too many task observers")
		return
	}
	ctx, cancel := context.WithCancel(c.Request.Context())
	stop := context.AfterFunc(s.streamCtx, cancel)
	defer stop()
	defer cancel()
	c.Request = c.Request.WithContext(ctx)
	defer func() { _ = sseController(c.Writer).SetWriteDeadline(time.Time{}) }()
	defer cancelResponseWrite(ctx, c.Writer)()

	// All errors remain ordinary JSON until the first consistent read succeeds.
	observation, err := s.observeAutopilot(ctx, id, after)
	if err != nil {
		s.autopilotError(c, err)
		return
	}
	if observation == nil {
		s.autopilotError(c, contract.ErrNotFound)
		return
	}
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-store")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")
	c.Status(http.StatusOK)
	var previous []byte
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		// Compare the full safe snapshot, not its revision alone. The durable
		// Stop latch can change without a journal event or a new revision.
		current, err := json.Marshal(observation.Snapshot)
		if err != nil {
			return
		}
		if previous == nil || observation.Reset || !bytes.Equal(previous, current) {
			if s.sendAutopilotObservation(c, observation) != nil {
				return
			}
			previous = current
		} else if s.writeAutopilotFrame(c, ": keepalive\n\n") != nil {
			return
		}
		if observation.Snapshot.Task.State.Terminal() {
			return
		}
		after = observation.Watermark
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		observation, err = s.observeAutopilot(ctx, id, after)
		if err != nil || observation == nil {
			// Closing signals stale observation. It never changes task state.
			return
		}
	}
}

func (s *Server) observeAutopilot(ctx context.Context, id string, after int64) (*contract.AutopilotObservation, error) {
	read, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return s.autopilot.Observe(read, id, after)
}

func (s *Server) sendAutopilotObservation(c *gin.Context, observation *contract.AutopilotObservation) error {
	data, err := json.Marshal(observation)
	if err != nil {
		return err
	}
	kind := "snapshot"
	if observation.Reset {
		kind = "reset"
	}
	return s.writeAutopilotFrame(c, fmt.Sprintf("id: %d\nevent: %s\ndata: %s\n\n", observation.Watermark, kind, data))
}

func (s *Server) writeAutopilotFrame(c *gin.Context, frame string) error {
	controller := sseController(c.Writer)
	if err := controller.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err
	}
	if _, err := fmt.Fprint(c.Writer, frame); err != nil {
		return err
	}
	return s.flushSSE(c)
}
