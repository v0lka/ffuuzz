package model

import "errors"

// ErrMLPaused prevents archived ML configurations from executing in a paused runtime.
var ErrMLPaused = errors.New("ML is paused; disable ML settings before starting the campaign")
