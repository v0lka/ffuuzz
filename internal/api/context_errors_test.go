package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/operations"
	"github.com/gin-gonic/gin"
	"github.com/rs/zerolog"
)

func TestContextErrorsKeepTheirStatusWithoutParentCancellation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"timeout", fmt.Errorf("PRIVATE_DETAIL: %w", context.DeadlineExceeded), 504, "TIMEOUT"},
		{"cancelled", fmt.Errorf("PRIVATE_DETAIL: %w", context.Canceled), 499, "CANCELED"},
		{"typed_timeout", operations.Fail("TIMEOUT", "request timed out", operations.KindTimeout), 504, "TIMEOUT"},
		{"internal", errors.New("PRIVATE_DETAIL"), 500, "READ_FAILED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			s := newTestServer(t)
			s.logger = zerolog.New(&logs)
			response := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(response)
			ctx.Request = httptest.NewRequest("GET", "/", nil)
			s.operationStoreError(ctx, "READ_FAILED", tc.err)
			if response.Code != tc.status || !strings.Contains(response.Body.String(), tc.code) || strings.Contains(response.Body.String(), "PRIVATE_DETAIL") || ctx.Request.Context().Err() != nil {
				t.Fatal(response.Code, response.Body.String())
			}
			if strings.Contains(logs.String(), `"level":"error"`) != (tc.status == 500) {
				t.Fatal("context failure was logged as an internal failure", logs.String())
			}
		})
	}
}
