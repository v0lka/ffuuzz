package api

import (
	"net/http"
	"strings"
	"testing"
)

// Autopilot's published envelope must retain its narrower application budget.
func TestAutopilotWireRequestLimits(t *testing.T) {
	checked := 0
	for _, route := range ControlWireContracts() {
		if route.Method != http.MethodPost || !strings.HasPrefix(route.Path, "/autopilot/") || route.Request == nil {
			continue
		}
		checked++
		if route.RequestLimit != 256<<10 {
			t.Errorf("%s publishes %d bytes instead of 256 KiB", route.Path, route.RequestLimit)
		}
	}
	if checked != 7 {
		t.Fatal("request limit coverage changed", checked)
	}
}
