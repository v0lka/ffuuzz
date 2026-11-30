package findingreport

import (
	"bytes"
	"encoding/base64"
	"fmt"

	"ffuuzz/internal/model"
)

// ContentBytes restores binary exports for downloads while text remains UTF-8.
func (e Export) ContentBytes() ([]byte, error) {
	switch e.Encoding {
	case "":
		if e.Format == "pdf" {
			return nil, fmt.Errorf("PDF export requires base64 encoding")
		}
		if len(e.Content) > MaxCampaignReportBytes {
			return nil, model.ErrReportLimit
		}
		return []byte(e.Content), nil
	case "base64":
		if e.Format != "pdf" || e.MIMEType != "application/pdf" {
			return nil, fmt.Errorf("unsupported binary export")
		}
		// Check the encoded length before allocating the decoded file buffer.
		if len(e.Content) > base64.StdEncoding.EncodedLen(MaxCampaignReportBytes) {
			return nil, model.ErrReportLimit
		}
		data, err := base64.StdEncoding.Strict().DecodeString(e.Content)
		if err != nil {
			return nil, fmt.Errorf("invalid binary export encoding")
		}
		if len(data) > MaxCampaignReportBytes {
			return nil, model.ErrReportLimit
		}
		if !bytes.HasPrefix(data, []byte("%PDF-")) {
			return nil, fmt.Errorf("invalid PDF export")
		}
		return data, nil
	default:
		return nil, fmt.Errorf("unsupported export encoding")
	}
}
