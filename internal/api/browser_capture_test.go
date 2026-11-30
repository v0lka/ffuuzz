package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/browsercapture"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

const browserAPIID = "11111111-1111-4111-8111-111111111111"

type browserAPIManual struct {
	availability model.BrowserAvailability
	result       *model.BrowserCaptureSession
	err          error
	calls        int
	starts       []model.BrowserCaptureConfig
	stops, gets  []string
	pages        [][2]int
	members      []struct {
		id            string
		limit, offset int
	}
}

func (m *browserAPIManual) Activity() []model.TrafficActivity {
	if m.result == nil {
		return nil
	}
	return []model.TrafficActivity{{ID: m.result.ID, Kind: "browser", Phase: "running"}}
}

func TestTrafficActivityReportsOnlyLiveIdentities(t *testing.T) {
	manual := &browserAPIManual{result: &model.BrowserCaptureSession{BrowserCaptureConfig: model.BrowserCaptureConfig{
		ID: browserAPIID, TargetURL: "https://private.example.test",
	}}}
	server := browserAPIServer(t, manual)
	response := httptest.NewRecorder()
	server.router.ServeHTTP(response, httptest.NewRequest("GET", "/api/v1/traffic/activity", nil))
	want := `[{"id":"` + browserAPIID + `","kind":"browser","phase":"running"}]`
	if response.Code != 200 || response.Body.String() != want || response.Header().Get("Cache-Control") != "no-store" || manual.calls != 0 {
		t.Fatalf("unexpected traffic activity: %d %s", response.Code, response.Body.String())
	}
}
func (m *browserAPIManual) Availability(context.Context) model.BrowserAvailability {
	m.calls++
	return m.availability
}
func (m *browserAPIManual) Start(_ context.Context, in model.BrowserCaptureConfig) (*model.BrowserCaptureSession, error) {
	m.calls++
	m.starts = append(m.starts, in)
	return m.result, m.err
}
func (m *browserAPIManual) Stop(_ context.Context, id string) (*model.BrowserCaptureSession, error) {
	m.calls++
	m.stops = append(m.stops, id)
	return m.result, m.err
}
func (m *browserAPIManual) Get(_ context.Context, id string) (*model.BrowserCaptureSession, error) {
	m.calls++
	m.gets = append(m.gets, id)
	return m.result, m.err
}
func (m *browserAPIManual) List(_ context.Context, limit, offset int) (model.BrowserCaptureSessionsPage, error) {
	m.calls++
	m.pages = append(m.pages, [2]int{limit, offset})
	return model.BrowserCaptureSessionsPage{Items: []model.BrowserCaptureSession{}, Limit: limit, Offset: offset}, m.err
}
func (m *browserAPIManual) Recordings(_ context.Context, id string, limit, offset int) (model.BrowserCaptureRecordingsPage, error) {
	m.calls++
	m.members = append(m.members, struct {
		id            string
		limit, offset int
	}{id, limit, offset})
	return model.BrowserCaptureRecordingsPage{Items: []model.BrowserCaptureRecording{}, Limit: limit, Offset: offset}, m.err
}

func browserAPIServer(t *testing.T, manual operations.ManualBrowser, opts ...func(*testServerConfig)) *Server {
	t.Helper()
	service := operations.NewEphemeral(operations.Config{BrowserCapture: manual})
	t.Cleanup(func() {
		if err := service.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
	setup := []func(*testServerConfig){func(c *testServerConfig) { c.Operations = service; c.Addr = "127.0.0.1:8081" }}
	setup = append(setup, opts...)
	return newTestServer(t, setup...)
}

func browserAPIRequest(server *Server, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	server.router.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
	return w
}

func browserAPIJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func browserAPIConfig() model.BrowserCaptureConfig {
	return model.BrowserCaptureConfig{ID: browserAPIID, TargetURL: "https://capture.test/login?tab=one", AllowedOrigins: []string{"https://capture.test", "https://identity.test:8443"}}
}

func TestBrowserCaptureAPIRejectsInvalidJSONBeforeStarting(t *testing.T) {
	manual := &browserAPIManual{}
	server := browserAPIServer(t, manual)
	valid := browserAPIJSON(t, browserAPIConfig())
	for _, tc := range []struct {
		name, body, code string
		status           int
	}{
		{"unknown_field", strings.TrimSuffix(valid, "}") + `,"headers":{"Authorization":"PRIVATE_BROWSER_TOKEN"}}`, "INVALID_BROWSER_CAPTURE", http.StatusBadRequest},
		{"trailing_object", valid + ` {}`, "INVALID_BROWSER_CAPTURE", http.StatusBadRequest},
		{"trailing_literal", valid + ` true`, "INVALID_BROWSER_CAPTURE", http.StatusBadRequest},
		{"malformed", `{"id":`, "INVALID_BROWSER_CAPTURE", http.StatusBadRequest},
		{"oversized", `{"id":"` + browserAPIID + `","target_url":"https://capture.test/` + strings.Repeat("x", 64<<10) + `"}`, "BODY_TOO_LARGE", http.StatusRequestEntityTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := browserAPIRequest(server, "POST", "/api/v1/browser-capture/sessions", tc.body)
			var payload map[string]any
			decodeErr := json.Unmarshal(w.Body.Bytes(), &payload)
			requestID, _ := payload["request_id"].(string)
			if w.Code != tc.status || decodeErr != nil || payload["error"] != tc.code || requestID == "" || strings.Contains(w.Body.String(), "PRIVATE_BROWSER_TOKEN") {
				t.Fatal(w.Code, w.Body.String())
			}
		})
	}
	if manual.calls != 0 {
		t.Fatal("invalid input reached the manual browser capability", manual.calls)
	}
}

func TestBrowserCaptureAPIStartPreservesClientIdentityAndAcceptedFailures(t *testing.T) {
	input := browserAPIConfig()
	manual := &browserAPIManual{result: &model.BrowserCaptureSession{BrowserCaptureConfig: input, BrowserCaptureProgress: model.BrowserCaptureProgress{Status: "starting"}}}
	server := browserAPIServer(t, manual)
	// Client session identity, rather than an operation receipt, makes retries stable.
	for range 2 {
		w := browserAPIRequest(server, "POST", "/api/v1/browser-capture/sessions", browserAPIJSON(t, input))
		var out model.BrowserCaptureSession
		if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &out) != nil || out.ID != input.ID || out.Status != "starting" || w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal(w.Code, w.Body.String())
		}
	}
	if len(manual.starts) != 2 || !reflect.DeepEqual(manual.starts[0], input) || !reflect.DeepEqual(manual.starts[1], input) {
		t.Fatal("transport rewrote the accepted identity or launch arguments", manual.starts)
	}
	manual.result.BrowserCaptureProgress = model.BrowserCaptureProgress{Status: "failed", Reason: "CHROME_NOT_FOUND", Partial: true, ProcessExited: true, ProfileRemoved: true}
	w := browserAPIRequest(server, "POST", "/api/v1/browser-capture/sessions", browserAPIJSON(t, input))
	var failed model.BrowserCaptureSession
	if w.Code != http.StatusAccepted || json.Unmarshal(w.Body.Bytes(), &failed) != nil || failed.ID != input.ID || failed.Status != "failed" || failed.Reason != "CHROME_NOT_FOUND" {
		t.Fatal("accepted launch failure became an HTTP rejection", w.Code, w.Body.String())
	}
}

func TestBrowserCaptureAPIStatusAvailabilityAndExactStopIdentity(t *testing.T) {
	stale := "22222222-2222-4222-8222-222222222222"
	manual := &browserAPIManual{availability: model.BrowserAvailability{Code: "CHROME_NOT_FOUND"}, result: &model.BrowserCaptureSession{BrowserCaptureConfig: model.BrowserCaptureConfig{ID: stale}, BrowserCaptureProgress: model.BrowserCaptureProgress{Status: "flushing", FinalizationPending: true, Stats: model.BrowserCaptureStats{Attempted: 2, Saved: 1, InFlight: 1}}}}
	server := browserAPIServer(t, manual)
	w := browserAPIRequest(server, "GET", "/api/v1/browser-capture/availability", "")
	var availability model.BrowserAvailability
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &availability) != nil || availability.Available || availability.Code != "CHROME_NOT_FOUND" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal(w.Code, w.Body.String())
	}
	w = browserAPIRequest(server, "GET", "/api/v1/browser-capture/sessions/"+stale, "")
	var session model.BrowserCaptureSession
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &session) != nil || session.ID != stale || session.Status != "flushing" || !session.FinalizationPending || session.Stats.InFlight != 1 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = browserAPIRequest(server, "POST", "/api/v1/browser-capture/sessions/"+stale+"/stop", "")
	if w.Code != http.StatusAccepted || !reflect.DeepEqual(manual.stops, []string{stale}) || !reflect.DeepEqual(manual.gets, []string{stale}) {
		t.Fatal("stop was redirected away from its explicit session", w.Code, manual.stops, manual.gets)
	}
}

func TestBrowserCaptureAPIPagesKeepEmptyEnvelopesAndBounds(t *testing.T) {
	manual := &browserAPIManual{}
	server := browserAPIServer(t, manual)
	for _, route := range []string{"/api/v1/browser-capture/sessions", "/api/v1/browser-capture/sessions/" + browserAPIID + "/recordings"} {
		for _, tc := range []struct {
			query                 string
			limit, offset, status int
		}{
			{"", 50, 0, 200}, {"?limit=2&offset=3", 2, 3, 200}, {"?limit=99&offset=1000001", 50, 1000000, 200},
			{"?limit=bad&offset=bad", 50, 0, 200}, {"?limit=-1", 0, 0, 400}, {"?offset=-1", 0, 0, 400},
		} {
			before := manual.calls
			w := browserAPIRequest(server, "GET", route+tc.query, "")
			if w.Code != tc.status {
				t.Fatal(route+tc.query, w.Code, w.Body.String())
			}
			if tc.status != http.StatusOK {
				if manual.calls != before {
					t.Fatal("invalid page reached storage")
				}
				continue
			}
			var out struct {
				Items   json.RawMessage `json:"items"`
				Limit   int             `json:"limit"`
				Offset  int             `json:"offset"`
				HasMore bool            `json:"has_more"`
			}
			if json.Unmarshal(w.Body.Bytes(), &out) != nil || string(out.Items) != "[]" || out.Limit != tc.limit || out.Offset != tc.offset || out.HasMore || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("empty page lost its bounded envelope", w.Body.String())
			}
			if strings.HasSuffix(route, "/recordings") {
				got := manual.members[len(manual.members)-1]
				if got.id != browserAPIID || got.limit != tc.limit || got.offset != tc.offset {
					t.Fatal("wrong provenance selection", got)
				}
			} else if got := manual.pages[len(manual.pages)-1]; got != [2]int{tc.limit, tc.offset} {
				t.Fatal("wrong session page selection", got)
			}
		}
	}
}

func TestBrowserCaptureAPIRejectsMalformedPathIdentities(t *testing.T) {
	manual := &browserAPIManual{}
	server := browserAPIServer(t, manual)
	for _, tc := range []struct{ method, path string }{{"GET", "/api/v1/browser-capture/sessions/not-a-uuid"}, {"POST", "/api/v1/browser-capture/sessions/not-a-uuid/stop"}, {"GET", "/api/v1/browser-capture/sessions/not-a-uuid/recordings"}} {
		w := browserAPIRequest(server, tc.method, tc.path, "")
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), `"error":"INVALID_ID"`) {
			t.Fatal(tc, w.Code, w.Body.String())
		}
	}
	if manual.calls != 0 {
		t.Fatal("malformed resource identity reached the capability")
	}
}

func TestBrowserCaptureAPIErrorsArePublicAndPrivateCausesStayPrivate(t *testing.T) {
	for _, tc := range []struct {
		code   string
		status int
	}{
		{"INVALID_BROWSER_CAPTURE", 400}, {"BROWSER_CAPTURE_CONFLICT", 409}, {"BROWSER_CAPTURE_BUSY", 409},
		{"BROWSER_CAPTURE_NOT_FOUND", 404}, {"BROWSER_CAPTURE_UNAVAILABLE", 503}, {"", 500},
	} {
		t.Run(tc.code, func(t *testing.T) {
			private := errors.New("PRIVATE_BROWSER_SQL_PROFILE_TOKEN")
			failure := private
			code := tc.code
			if code != "" {
				failure = errors.Join(private, &browsercapture.Error{Code: code})
			} else {
				code = "OPERATION_FAILED"
			}
			manual := &browserAPIManual{err: failure}
			server := browserAPIServer(t, manual)
			for _, request := range []struct{ method, path, body string }{
				{"POST", "/api/v1/browser-capture/sessions", browserAPIJSON(t, browserAPIConfig())},
				{"GET", "/api/v1/browser-capture/sessions/" + browserAPIID, ""},
				{"POST", "/api/v1/browser-capture/sessions/" + browserAPIID + "/stop", ""},
				{"GET", "/api/v1/browser-capture/sessions", ""},
				{"GET", "/api/v1/browser-capture/sessions/" + browserAPIID + "/recordings", ""},
			} {
				w := browserAPIRequest(server, request.method, request.path, request.body)
				var out map[string]any
				decodeErr := json.Unmarshal(w.Body.Bytes(), &out)
				requestID, _ := out["request_id"].(string)
				if w.Code != tc.status || decodeErr != nil || out["error"] != code || requestID == "" || strings.Contains(w.Body.String(), "PRIVATE_BROWSER") {
					t.Fatal(request.path, w.Code, w.Body.String())
				}
			}
		})
	}
}

func TestBrowserCaptureAPIAbsentProviderIsExplicitlyUnavailable(t *testing.T) {
	server := browserAPIServer(t, nil)
	w := browserAPIRequest(server, "GET", "/api/v1/browser-capture/availability", "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"code":"BROWSER_CAPTURE_UNAVAILABLE"`) {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/api/v1/browser-capture/sessions", browserAPIJSON(t, browserAPIConfig())},
		{"GET", "/api/v1/browser-capture/sessions/" + browserAPIID, ""},
		{"POST", "/api/v1/browser-capture/sessions/" + browserAPIID + "/stop", ""},
		{"GET", "/api/v1/browser-capture/sessions", ""},
		{"GET", "/api/v1/browser-capture/sessions/" + browserAPIID + "/recordings", ""},
	} {
		w := browserAPIRequest(server, tc.method, tc.path, tc.body)
		if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), `"error":"BROWSER_CAPTURE_UNAVAILABLE"`) {
			t.Fatal(tc.path, w.Code, w.Body.String())
		}
	}
}

func TestBrowserCaptureAPIActualAccessGuardProtectsEveryRoute(t *testing.T) {
	token := strings.Repeat("browser-private-token-", 3)
	manual := &browserAPIManual{result: &model.BrowserCaptureSession{BrowserCaptureConfig: model.BrowserCaptureConfig{ID: browserAPIID}}}
	server := browserAPIServer(t, manual, func(c *testServerConfig) { c.APIToken = token })
	for _, route := range []struct {
		method, path, body string
		status             int
	}{
		{"GET", "/api/v1/browser-capture/availability", "", 200},
		{"POST", "/api/v1/browser-capture/sessions", browserAPIJSON(t, browserAPIConfig()), 202},
		{"GET", "/api/v1/browser-capture/sessions", "", 200},
		{"GET", "/api/v1/browser-capture/sessions/" + browserAPIID, "", 200},
		{"POST", "/api/v1/browser-capture/sessions/" + browserAPIID + "/stop", "", 202},
		{"GET", "/api/v1/browser-capture/sessions/" + browserAPIID + "/recordings", "", 200},
	} {
		before := manual.calls
		for _, denied := range []struct {
			token, origin string
			status        int
		}{{"", "", 401}, {"wrong", "", 401}, {token, "https://untrusted.test", 403}} {
			r := httptest.NewRequest(route.method, "http://localhost:8081"+route.path, strings.NewReader(route.body))
			r.RemoteAddr = "127.0.0.1:12345"
			if denied.token != "" {
				r.Header.Set("Authorization", "Bearer "+denied.token)
			}
			if denied.origin != "" {
				r.Header.Set("Origin", denied.origin)
			}
			w := httptest.NewRecorder()
			server.httpServer.Handler.ServeHTTP(w, r)
			if w.Code != denied.status || manual.calls != before || strings.Contains(w.Body.String(), token) {
				t.Fatal("access guard did not fence manual browser effects", route.path, w.Code, w.Body.String(), manual.calls)
			}
		}
		r := httptest.NewRequest(route.method, "http://localhost:8081"+route.path, strings.NewReader(route.body))
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		server.httpServer.Handler.ServeHTTP(w, r)
		if w.Code != route.status || manual.calls != before+1 {
			t.Fatal("authorized request did not use the shared capability", route.path, w.Code, w.Body.String())
		}
	}
}
