package mitm

import (
	"errors"
	"net/http"
)

// Flushing preserves streaming progress without detaching capture from proxy shutdown.
type flushingResponseWriter struct{ http.ResponseWriter }

func (w flushingResponseWriter) Write(data []byte) (int, error) {
	n, err := w.ResponseWriter.Write(data)
	if err == nil {
		err = http.NewResponseController(w.ResponseWriter).Flush()
		if errors.Is(err, http.ErrNotSupported) {
			err = nil
		}
	}
	return n, err
}
