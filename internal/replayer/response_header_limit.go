package replayer

import (
	"errors"
	"regexp"

	"ffuuzz/internal/model"
	"golang.org/x/net/http2"
)

var responseHeaderLimitMessage = regexp.MustCompile(`^net/http: server response headers exceeded [1-9][0-9]* bytes; aborted$`)

// Go exposes no sentinel for HTTP/1's local header cap. Match only its exact
// diagnostic; HTTP/2's typed bridge also distinguishes local limits from peer resets.
func responseHeaderLimitError(err error) error {
	if err == nil || errors.Is(err, model.ErrResponseHeadersTooLarge) {
		return err
	}
	var stream http2.StreamError
	if errors.As(err, &stream) && stream.Code == http2.ErrCodeProtocol && stream.Cause != nil {
		message := stream.Cause.Error()
		if message == "http2: response header list larger than advertised limit" || message == "header list too large" {
			return errors.Join(model.ErrResponseHeadersTooLarge, err)
		}
	}
	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		if responseHeaderLimitMessage.MatchString(cause.Error()) || cause.Error() == "http: suspiciously long trailer after chunked body" {
			return errors.Join(model.ErrResponseHeadersTooLarge, err)
		}
		// HTTP/2's large-fragment guard erases the local size-limit cause into
		// PROTOCOL_ERROR or COMPRESSION_ERROR. Other parse failures share those codes,
		// so preserve uncertainty rather than claiming a specific local limit.
		if cause.Error() == "connection error: PROTOCOL_ERROR" || cause.Error() == "connection error: COMPRESSION_ERROR" {
			return errors.Join(model.ErrResponseCaptureIncomplete, err)
		}
	}
	return err
}
