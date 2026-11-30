package api

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"reflect"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
)

const maxJSONRequestBytes = 2 << 20
const maxControlBodyBytes = 12 << 20
const requestBodyTimeout = 30 * time.Second

func decodeRequestJSON(c *gin.Context, dst any, limit int64, empty, strict bool) error {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, limit)
	decoder := json.NewDecoder(c.Request.Body)
	if strict {
		decoder.DisallowUnknownFields()
	}
	if err := decoder.Decode(dst); err != nil {
		if empty && errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		if err == nil {
			return errors.New("expected one JSON document")
		}
		return err
	}
	value := reflect.ValueOf(dst)
	for value.Kind() == reflect.Pointer {
		if value.IsNil() {
			return errors.New("a JSON object is required")
		}
		value = value.Elem()
	}
	return binding.Validator.ValidateStruct(dst)
}

func requestJSONError(c *gin.Context, err error, code, invalid, tooLarge string) {
	var sizeError *http.MaxBytesError
	var networkError net.Error
	switch {
	case errors.As(err, &sizeError):
		errorResponse(c, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", tooLarge)
	case errors.As(err, &networkError) && networkError.Timeout():
		errorResponse(c, http.StatusRequestTimeout, "REQUEST_TIMEOUT", "request body read timed out")
	default:
		errorResponse(c, http.StatusBadRequest, code, invalid)
	}
}

// Existing JSON routes keep accepting unknown fields, with bounded input and
// required-field validation. Optional bodies accept EOF, never malformed JSON.
func bindJSON(c *gin.Context, dst any, empty bool, code string) bool {
	if err := decodeRequestJSON(c, dst, maxJSONRequestBytes, empty, false); err != nil {
		requestJSONError(c, err, code, "invalid request body", "JSON request body exceeds 2 MiB")
		return false
	}
	return true
}

// bindStrictJSON preserves each route's limits and public error messages.
func bindStrictJSON(c *gin.Context, dst any, limit int64, invalid, tooLarge string) bool {
	if err := decodeRequestJSON(c, dst, limit, false, true); err != nil {
		requestJSONError(c, err, "INVALID_BODY", invalid, tooLarge)
		return false
	}
	return true
}

// A read deadline bounds uploads without imposing a write deadline on SSE or
// long-running operations. EOF/Close clear it for keep-alive reuse.
func limitRequestBodies(next http.Handler, timeout time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Body == nil || r.Body == http.NoBody {
			next.ServeHTTP(w, r)
			return
		}
		if r.ContentLength > maxControlBodyBytes {
			accessError(w, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "request body exceeds 12 MiB")
			return
		}
		controller := http.NewResponseController(w)
		_ = controller.SetReadDeadline(time.Now().Add(timeout))
		r.Body = &deadlineBody{ReadCloser: http.MaxBytesReader(w, r.Body, maxControlBodyBytes), controller: controller}
		next.ServeHTTP(w, r)
	})
}

type deadlineBody struct {
	io.ReadCloser
	controller *http.ResponseController
}

func (b *deadlineBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		_ = b.controller.SetReadDeadline(time.Time{})
	}
	return n, err
}
func (b *deadlineBody) Close() error {
	err := b.ReadCloser.Close()
	_ = b.controller.SetReadDeadline(time.Time{})
	return err
}
