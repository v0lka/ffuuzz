// Package logging provides structured logging configuration using zerolog.
package logging

import (
	"io"
	"os"

	"github.com/rs/zerolog"
)

// New creates a zerolog.Logger writing JSON to the given writer.
// If w is nil, os.Stderr is used.
func New(w io.Writer) zerolog.Logger {
	if w == nil {
		w = os.Stderr
	}
	return zerolog.New(w).With().Timestamp().Logger()
}
