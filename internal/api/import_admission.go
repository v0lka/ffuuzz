package api

import (
	"context"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

// Acquiring before reading the body prevents queued uploads from retaining parsed models.
func (s *Server) admitRecordingImport(c *gin.Context) (func(), bool) {
	ctx, finish, err := s.recordingOps.BeginRecordingImport(c.Request.Context())
	if err != nil {
		s.operationError(c, err)
		return nil, false
	}
	// Request cancellation alone does not interrupt a socket waiting for upload bytes.
	work, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.streamCtx, cancel)
	interrupt := cancelUploadRead(work, c.Writer)
	c.Request = c.Request.WithContext(work)
	return func() { interrupt(); stop(); cancel(); finish() }, true
}

// Drain the deadline callback before the connection can serve another request.
func cancelUploadRead(ctx context.Context, writer http.ResponseWriter) func() {
	controller := sseController(writer)
	done := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { _ = controller.SetReadDeadline(time.Now()); close(done) })
	return func() {
		if !stop() {
			<-done
		}
		_ = controller.SetReadDeadline(time.Time{})
	}
}
