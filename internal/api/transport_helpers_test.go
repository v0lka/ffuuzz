package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/operations"
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
)

func TestStrictJSONRoutesKeepLimitsAndRejectBeforeEffects(t *testing.T) {
	s := newTestServer(t)
	defer func() { _ = s.Shutdown(context.Background()) }()
	for _, route := range []struct {
		path, invalid, tooLarge string
		limit                   int
	}{
		{"/recordings/import/proto", "expected one protobuf JSON bundle with a files array", "protobuf JSON bundle exceeds 4 MiB", grpcschema.MaxJSONBytes},
		{"/grpc/replay", "expected one gRPC replay JSON request", "gRPC replay JSON exceeds 8 MiB", operations.MaxGRPCReplayInputBytes},
		{"/grpc/discover", "expected one gRPC action JSON request", "gRPC action JSON exceeds 8 MiB", operations.MaxGRPCReplayInputBytes},
	} {
		for _, input := range []struct {
			body   string
			status int
		}{
			{"", 400}, {" ", 400}, {"[]", 400}, {"{} {}", 400}, {"{} null", 400},
			{"{} PRIVATE_TRAILING", 400}, {`{"unexpected":"PRIVATE_FIELD"}`, 400},
			{strings.Repeat(" ", route.limit+1), 413},
			{"{}" + strings.Repeat(" ", route.limit), 413},
		} {
			w := httptest.NewRecorder()
			req := httptest.NewRequest("POST", "/api/v1"+route.path, strings.NewReader(input.body))
			req.ContentLength = -1
			req.Header.Set("Content-Type", "application/json; charset=utf-8")
			s.router.ServeHTTP(w, req)
			var body struct{ Error, Message string }
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			wantCode, wantMessage := "INVALID_BODY", route.invalid
			if input.status == 413 {
				wantCode, wantMessage = "BODY_TOO_LARGE", route.tooLarge
			}
			if w.Code != input.status || body.Error != wantCode || body.Message != wantMessage || strings.Contains(w.Body.String(), "PRIVATE_") {
				t.Fatalf("%s: %d %s", route.path, w.Code, w.Body.String())
			}
		}
	}
}

func TestApplicationPagesPreserveBoundsEmptyBodiesAndPublicErrors(t *testing.T) {
	for _, tc := range []struct {
		query                 string
		rows                  []string
		err                   error
		status, limit, offset int
	}{
		{"", nil, nil, 204, 50, 0},
		{"?limit=2&offset=3", []string{"second", "first"}, nil, 200, 2, 3},
		{"?limit=99&offset=2000000", nil, nil, 204, 50, 1000000},
		{"?limit=bad&offset=bad", nil, nil, 204, 50, 0},
		{"?limit=-1", nil, nil, 400, 0, 0},
		{"", []string{"PRIVATE_ROW"}, errors.New("PRIVATE_DB"), 500, 50, 0},
		{"", nil, operations.Fail("NOT_FOUND", "saved page not found", operations.KindNotFound), 404, 50, 0},
	} {
		s := &Server{logger: zerolog.Nop()}
		router := gin.New()
		router.Use(s.requestIDMiddleware())
		calls := 0
		router.GET("/items/:id", operationPage(s, "id", func(_ context.Context, id string, limit, offset int) ([]string, error) {
			calls++
			if id != "selected" || limit != tc.limit || offset != tc.offset {
				t.Fatalf("unexpected selection: %s %d %d", id, limit, offset)
			}
			return tc.rows, tc.err
		}))
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/items/selected"+tc.query, nil)
		req.Header.Set("X-Request-ID", "shared-page")
		router.ServeHTTP(w, req)
		wantCalls := 1
		if tc.status == 400 {
			wantCalls = 0
		}
		if w.Code != tc.status || calls != wantCalls || strings.Contains(w.Body.String(), "PRIVATE_") {
			t.Fatal(w.Code, calls, w.Body.String())
		}
		if tc.status == 204 && (w.Body.Len() != 0 || w.Header().Get("Content-Type") != "") {
			t.Fatal("empty page acquired a JSON body")
		}
		if tc.status == 200 && w.Body.String() != `["second","first"]` {
			t.Fatal("page order changed", w.Body.String())
		}
		if tc.status >= 400 && !strings.Contains(w.Body.String(), `"request_id":"shared-page"`) {
			t.Fatal("request identity lost", w.Body.String())
		}
	}
}
