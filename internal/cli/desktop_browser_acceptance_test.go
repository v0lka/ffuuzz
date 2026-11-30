package cli

import (
	"net/http"
	"testing"

	"ffuuzz/internal/model"
)

// Read-only checks exercise the shipped wiring without starting a browser.
func (p *desktopAcceptanceProcess) checkBrowserCaptureReads(t *testing.T) {
	t.Helper()
	var availability model.BrowserAvailability
	p.request(t, http.MethodGet, "/api/v1/browser-capture/availability", nil, "", http.StatusOK, &availability)
	switch availability.Code {
	case "AVAILABLE", "CHROME_NOT_FOUND", "CHROME_INVALID", "CHROME_UNSUPPORTED":
	default:
		t.Fatal("packaged browser capture capability is not composed", availability.Code)
	}
	if availability.Available != (availability.Code == "AVAILABLE") || availability.Available && availability.Version == "" {
		t.Fatal("packaged browser availability is inconsistent")
	}
	var history model.BrowserCaptureSessionsPage
	p.request(t, http.MethodGet, "/api/v1/browser-capture/sessions?limit=2&offset=0", nil, "", http.StatusOK, &history)
	if history.Items == nil || len(history.Items) != 0 || history.Limit != 2 || history.Offset != 0 || history.HasMore {
		t.Fatal("read-only browser checks created work or lost the empty-page contract")
	}
}
