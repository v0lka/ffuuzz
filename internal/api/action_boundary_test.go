package api

import (
	"context"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/gin-gonic/gin"
)

type grpcIdentityFixture struct {
	gRPCOps
	ids []string
}

func (f *grpcIdentityFixture) accepted(id string) (*operations.Operation, error) {
	f.ids = append(f.ids, id)
	return &operations.Operation{ID: "11111111-1111-4111-8111-111111111111", Status: "QUEUED"}, nil
}
func (f *grpcIdentityFixture) StopGRPCCampaign(_ context.Context, in operations.GRPCStopAction) (*operations.Operation, error) {
	return f.accepted(in.ID)
}
func (f *grpcIdentityFixture) ReproduceGRPC(_ context.Context, in operations.GRPCIDAction) (*operations.Operation, error) {
	return f.accepted(in.ID)
}
func (f *grpcIdentityFixture) ReplayGRPCRecording(_ context.Context, in operations.GRPCRecordingAction) (*operations.Operation, error) {
	return f.accepted(in.ID)
}

// Canonical equality must not rewrite persisted action arguments or retry fingerprints.
func TestGRPCActionPathIdentityPreservesOriginalSpelling(t *testing.T) {
	const pathID = "ABCDEFAB-CDEF-4ABC-8DEF-ABCDEFABCDEF"
	for _, action := range []struct {
		name    string
		handler func(*Server) gin.HandlerFunc
	}{{"stop", (*Server).grpcStopHandler}, {"reproduce", (*Server).grpcReproduceHandler}, {"replay", (*Server).grpcReplayRecordingHandler}} {
		t.Run(action.name, func(t *testing.T) {
			fixture := &grpcIdentityFixture{}
			s := newTestServer(t)
			defer func() { _ = s.Shutdown(context.Background()) }()
			s.gRPCOps = fixture
			router := gin.New()
			router.POST("/:id", action.handler(s))
			for _, tc := range []struct {
				id     string
				status int
			}{
				{strings.ToLower(pathID), 202}, {pathID, 202}, {"", 202},
				{"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", 400}, {"not-an-id", 400},
			} {
				req := httptest.NewRequest("POST", "/"+pathID, strings.NewReader(`{"id":"`+tc.id+`","request_key":"identity-key"}`))
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				router.ServeHTTP(w, req)
				if w.Code != tc.status {
					t.Fatalf("body id %q: %d %s", tc.id, w.Code, w.Body.String())
				}
			}
			if len(fixture.ids) != 3 {
				t.Fatalf("invalid identity reached service: %v", fixture.ids)
			}
			for _, id := range fixture.ids {
				if id != pathID {
					t.Fatalf("raw receipt identity changed: %s", id)
				}
			}
		})
	}
}

type requestReadTimeout struct{}

func (requestReadTimeout) Error() string   { return "PRIVATE_TIMEOUT_DETAIL" }
func (requestReadTimeout) Timeout() bool   { return true }
func (requestReadTimeout) Temporary() bool { return false }

type timedOutBody struct{}

func (timedOutBody) Read([]byte) (int, error) { return 0, requestReadTimeout{} }

type optionalAnalysisFixture struct {
	analysisOps
	calls int
}

func (f *optionalAnalysisFixture) StartAnalysisBatch(context.Context, string, string, model.AnalysisBatchInput) (*model.AnalysisJob, error) {
	f.calls++
	return &model.AnalysisJob{ID: "11111111-1111-4111-8111-111111111111"}, nil
}

// Nested decoders must preserve size/deadline errors both before and after an object.
func TestActionJSONDecodersRespectBodyFailureStatus(t *testing.T) {
	for _, route := range []struct {
		name      string
		limit     int
		malformed string
		handler   func(*Server) gin.HandlerFunc
	}{
		{"browser", 64 << 10, "INVALID_BROWSER_CAPTURE", func(s *Server) gin.HandlerFunc { return s.startBrowserCapture }},
		{"analysis", 512 << 10, "INVALID_BODY", func(s *Server) gin.HandlerFunc { return s.analyzeCampaign }},
		{"crawl", 12 << 20, "INVALID_CRAWL", func(s *Server) gin.HandlerFunc { return s.startCrawl }},
	} {
		t.Run(route.name, func(t *testing.T) {
			router := gin.New()
			router.POST("/", route.handler(&Server{}))
			for _, tc := range []struct {
				name   string
				body   io.Reader
				status int
				code   string
			}{
				{"oversized object prefix", strings.NewReader(strings.Repeat(" ", route.limit+1)), 413, "BODY_TOO_LARGE"},
				{"oversized trailing whitespace", strings.NewReader("{}" + strings.Repeat(" ", route.limit)), 413, "BODY_TOO_LARGE"},
				{"initial timeout", timedOutBody{}, 408, "REQUEST_TIMEOUT"},
				{"trailing timeout", io.MultiReader(strings.NewReader("{}"), timedOutBody{}), 408, "REQUEST_TIMEOUT"},
				{"malformed", strings.NewReader("{PRIVATE_INVALID"), 400, route.malformed},
				{"second document", strings.NewReader("{} {}"), 400, route.malformed},
				{"unknown field", strings.NewReader(`{"PRIVATE_FIELD":1}`), 400, route.malformed},
			} {
				t.Run(tc.name, func(t *testing.T) {
					req := httptest.NewRequest("POST", "/", tc.body)
					req.ContentLength = -1
					w := httptest.NewRecorder()
					router.ServeHTTP(w, req)
					if w.Code != tc.status || !strings.Contains(w.Body.String(), `"error":"`+tc.code+`"`) || strings.Contains(w.Body.String(), "PRIVATE_") {
						t.Fatalf("%d %s", w.Code, w.Body.String())
					}
				})
			}
		})
	}
}

func TestAnalysisDecoderStillAcceptsOptionalEmptyBody(t *testing.T) {
	fixture := &optionalAnalysisFixture{}
	s := &Server{analysisOps: fixture}
	router := gin.New()
	router.POST("/", s.analyzeCampaign)
	for _, body := range []string{"", " \n", "{}"} {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		if w.Code != 202 {
			t.Fatalf("%q: %d %s", body, w.Code, w.Body.String())
		}
	}
	if fixture.calls != 3 {
		t.Fatal(fixture.calls)
	}
}
