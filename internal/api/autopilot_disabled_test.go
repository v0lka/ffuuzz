package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ffuuzz/internal/config"
	"ffuuzz/internal/settings"
)

func TestAutopilotDisabledRejectsAllPublicAdmissionAndObservation(t *testing.T) {
	s := newTestServer(t)
	for _, route := range []struct{ method, path string }{
		{"GET", ""}, {"POST", ""}, {"GET", "/" + autopilotTestID},
		{"POST", "/" + autopilotTestID + "/configure"}, {"POST", "/" + autopilotTestID + "/plan"},
		{"POST", "/" + autopilotTestID + "/start"}, {"POST", "/" + autopilotTestID + "/stop"},
		{"POST", "/" + autopilotTestID + "/messages"}, {"POST", "/" + autopilotTestID + "/answers"},
		{"GET", "/" + autopilotTestID + "/events?after=0"}, {"GET", "/" + autopilotTestID + "/stream?after=0"},
		{"GET", "/" + autopilotTestID + "/reports/" + autopilotTestReport}, {"GET", "/" + autopilotTestID + "/reports/" + autopilotTestReport + "/manifest"},
		{"GET", "/" + autopilotTestID + "/reports/" + autopilotTestReport + "/export"}, {"GET", "/" + autopilotTestID + "/attempts/" + autopilotTestReport},
	} {
		out := autopilotAPIRequest(s, route.method, route.path, "")
		if out.Code != 503 || !strings.Contains(out.Body.String(), `"error":"AUTOPILOT_UNAVAILABLE"`) {
			t.Fatalf("%s %s: %d %s", route.method, route.path, out.Code, out.Body.String())
		}
	}
}

func TestConfigAPIExposesEffectiveAutopilotSettingWithoutWritableSwitch(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte("FFUUZZ_AUTOPILOT_ENABLED=true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	cfg.AutopilotEnabled = false
	cfg.SettingOrigins = map[string]config.SettingOrigin{"autopilot_enabled": {Source: config.SettingFlag}}
	s := newTestServer(t, func(server *testServerConfig) { server.Settings = settings.New(path, cfg) })
	out := httptest.NewRecorder()
	s.router.ServeHTTP(out, httptest.NewRequest("GET", "/api/v1/config/runtime", nil))
	var active settings.RuntimeView
	if err := json.Unmarshal(out.Body.Bytes(), &active); err != nil || out.Code != 200 || active.Fields["autopilot_enabled"].Effective != "false" {
		t.Fatalf("public runtime flag: %d %+v %v", out.Code, active, err)
	}
	request := httptest.NewRequest(http.MethodPut, "/api/v1/config", strings.NewReader(`{"autopilot_enabled":true}`))
	request.Header.Set("Content-Type", "application/json")
	out = httptest.NewRecorder()
	s.router.ServeHTTP(out, request)
	if out.Code != 400 {
		t.Fatal("startup switch acknowledged as a saved edit", out.Code, out.Body.String())
	}
	saved, err := os.ReadFile(path)
	if err != nil || string(saved) != "FFUUZZ_AUTOPILOT_ENABLED=true\n" {
		t.Fatal("startup setting was overwritten", err)
	}
}
