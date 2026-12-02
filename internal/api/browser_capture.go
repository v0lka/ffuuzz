package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"

	"ffuuzz/internal/model"
	"github.com/gin-gonic/gin"
)

type browserCaptureOps interface {
	TrafficActivity() []model.TrafficActivity
	BrowserCaptureAvailability(context.Context) model.BrowserAvailability
	StartBrowserCapture(context.Context, model.BrowserCaptureConfig) (*model.BrowserCaptureSession, error)
	StopBrowserCapture(context.Context, string) (*model.BrowserCaptureSession, error)
	BrowserCaptureSession(context.Context, string) (*model.BrowserCaptureSession, error)
	BrowserCaptureSessions(context.Context, int, int) (model.BrowserCaptureSessionsPage, error)
	BrowserCaptureRecordings(context.Context, string, int, int) (model.BrowserCaptureRecordingsPage, error)
}

func (s *Server) trafficActivity(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, s.browserCaptureOps.TrafficActivity())
}

func (s *Server) browserCaptureAvailability(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.JSON(200, s.browserCaptureOps.BrowserCaptureAvailability(c.Request.Context()))
}

func (s *Server) startBrowserCapture(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 64<<10)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	var in model.BrowserCaptureConfig
	if err := decoder.Decode(&in); err != nil {
		requestJSONError(c, err, "INVALID_BROWSER_CAPTURE", "invalid manual browser capture configuration", "manual browser capture configuration exceeds 64 KiB")
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		requestJSONError(c, err, "INVALID_BROWSER_CAPTURE", "expected one JSON document", "manual browser capture configuration exceeds 64 KiB")
		return
	}
	out, err := s.browserCaptureOps.StartBrowserCapture(c.Request.Context(), in)
	s.privateOperationResponse(c, 202, out, err)
}

func (s *Server) getBrowserCapture(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}
	out, err := s.browserCaptureOps.BrowserCaptureSession(c.Request.Context(), id)
	s.privateOperationResponse(c, 200, out, err)
}

func (s *Server) stopBrowserCapture(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}
	out, err := s.browserCaptureOps.StopBrowserCapture(c.Request.Context(), id)
	s.privateOperationResponse(c, 202, out, err)
}

func (s *Server) listBrowserCaptures(c *gin.Context) {
	limit, offset, ok := s.parsePagination(c)
	if !ok {
		return
	}
	out, err := s.browserCaptureOps.BrowserCaptureSessions(c.Request.Context(), limit, offset)
	s.privateOperationResponse(c, 200, out, err)
}

func (s *Server) browserCaptureRecordings(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}
	limit, offset, ok := s.parsePagination(c)
	if !ok {
		return
	}
	out, err := s.browserCaptureOps.BrowserCaptureRecordings(c.Request.Context(), id, limit, offset)
	s.privateOperationResponse(c, 200, out, err)
}
