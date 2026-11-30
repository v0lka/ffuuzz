package mcp

import (
	"encoding/json"

	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

// Rendered exports were already sanitized by operations; clipping their string
// fields again would silently corrupt JSON, CSV and HTML after 2048 bytes.
func marshalToolData(data any) ([]byte, error) {
	// Generated prose is already bounded and advisory; never silently clip it.
	if report, ok := data.(*model.LLMReport); ok {
		if report == nil || !report.Advisory || len(report.Content) > 32<<10 {
			return nil, operations.Fail("UNSAFE_REPORT", "invalid advisory report", operations.KindInternal)
		}
		return json.Marshal(report)
	}
	if out, ok := data.(*findingreport.Export); ok {
		if out == nil || !out.Redacted {
			return nil, operations.Fail("UNSAFE_EXPORT", "export is not marked redacted", operations.KindInternal)
		}
		safe, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		// Reject oversized protocol messages; never return a successful partial file.
		if len(safe) > operations.MaxOutputBytes-64 {
			return nil, operations.Fail("OUTPUT_TOO_LARGE", "export exceeds MCP response limit; use the REST campaign report download or paginated findings export", operations.KindTooLarge)
		}
		return safe, nil
	}
	return operations.SanitizeJSON(data)
}
