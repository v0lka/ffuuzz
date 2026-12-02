package mcp

import (
	"errors"
	"net/http"
	"time"
)

// Bound each socket write without imposing a deadline on idle observation time.
// Unwrap preserves the SDK's access to the underlying HTTP controller.
type streamWriter struct{ http.ResponseWriter }

func (w *streamWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Keep authenticated evidence out of caches even when the SDK sets SSE headers.
func (w *streamWriter) WriteHeader(status int) {
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.ResponseWriter.WriteHeader(status)
}

func (w *streamWriter) writeDeadline() (func(), error) {
	w.Header().Set("Cache-Control", "no-store, no-transform")
	controller := http.NewResponseController(w.ResponseWriter)
	if err := controller.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return nil, err
	}
	return func() { _ = controller.SetWriteDeadline(time.Time{}) }, nil
}

func (w *streamWriter) Write(data []byte) (int, error) {
	clear, err := w.writeDeadline()
	if err != nil {
		return 0, err
	}
	defer clear()
	return w.ResponseWriter.Write(data)
}

func (w *streamWriter) FlushError() error {
	clear, err := w.writeDeadline()
	if err != nil {
		return err
	}
	defer clear()
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *streamWriter) Flush() { _ = w.FlushError() }
