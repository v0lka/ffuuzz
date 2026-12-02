package settings

import (
	"context"
	"errors"

	"ffuuzz/internal/config"
)

var ErrRuntimeUnavailable = errors.New("runtime settings are unavailable")

// RuntimeField describes an immutable startup observation; saved edits do not apply live.
type RuntimeField struct {
	Effective string               `json:"effective"`
	Source    config.SettingSource `json:"source"`
	Fallback  bool                 `json:"fallback,omitempty"`
	Redacted  bool                 `json:"redacted,omitempty"`
}

type RuntimeView struct {
	Fields          map[string]RuntimeField `json:"fields"`
	RestartRequired bool                    `json:"restart_required"`
}

// Runtime returns owned, redacted metadata separately from the literal file editor.
func (s *Service) Runtime(ctx context.Context) (*RuntimeView, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.runtime == nil {
		return nil, ErrRuntimeUnavailable
	}
	result := &RuntimeView{Fields: make(map[string]RuntimeField, len(s.runtime)), RestartRequired: true}
	for field, value := range s.runtime {
		result.Fields[field] = value
	}
	return result, nil
}
