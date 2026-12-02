package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestRequireUUIDParamValidation(t *testing.T) {
	tests := []struct {
		name  string
		input string
		want  bool
	}{
		{"valid v4", "550e8400-e29b-41d4-a716-446655440000", true},
		{"valid zeros", "00000000-0000-0000-0000-000000000000", true},
		{"short string", "c1", false},
		{"empty", "", false},
		{"sql injection", "'; DROP TABLE--", false},
		{"path traversal", "../../../etc/passwd", false},
		{"null byte", "550e8400-e29b-41d4-a716-44665544\x000", false},
		{"too long", "550e8400-e29b-41d4-a716-446655440000-extra", false},
		{"no dashes", "550e8400e29b41d4a716446655440000", true}, // uuid.Parse accepts this
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, _ := gin.CreateTestContext(httptest.NewRecorder())
			c.Params = gin.Params{{Key: "id", Value: tt.input}}
			if _, got := requireUUIDParam(c, "id"); got != tt.want {
				t.Errorf("requireUUIDParam(%q) accepted=%v, want %v", tt.input, got, tt.want)
			}
		})
	}
}

func TestRequireUUIDParam(t *testing.T) {
	gin.SetMode(gin.TestMode)

	t.Run("valid UUID", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, r := gin.CreateTestContext(w)
		r.GET("/test/:id", func(c *gin.Context) {
			id, ok := requireUUIDParam(c, "id")
			if !ok {
				return
			}
			c.String(http.StatusOK, id)
		})
		c.Request = httptest.NewRequest("GET", "/test/550e8400-e29b-41d4-a716-446655440000", nil)
		r.ServeHTTP(w, c.Request)

		if w.Code != http.StatusOK {
			t.Errorf("expected 200, got %d", w.Code)
		}
	})

	t.Run("invalid UUID", func(t *testing.T) {
		w := httptest.NewRecorder()
		c, r := gin.CreateTestContext(w)
		r.GET("/test/:id", func(c *gin.Context) {
			_, ok := requireUUIDParam(c, "id")
			if !ok {
				return
			}
			c.String(http.StatusOK, "should not reach")
		})
		c.Request = httptest.NewRequest("GET", "/test/not-a-uuid", nil)
		r.ServeHTTP(w, c.Request)

		if w.Code != http.StatusBadRequest {
			t.Errorf("expected 400, got %d", w.Code)
		}
	})
}

// Every valid spelling yields the same path identity for storage and task lookup.
func TestRequireUUIDParamNormalizesAliases(t *testing.T) {
	const id = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	for _, alias := range []string{strings.ToUpper(id), "urn:uuid:" + id, "{" + id + "}", strings.ReplaceAll(id, "-", "")} {
		t.Run(alias, func(t *testing.T) {
			w := httptest.NewRecorder()
			c, _ := gin.CreateTestContext(w)
			c.Params = gin.Params{{Key: "id", Value: alias}}
			if got, ok := requireUUIDParam(c, "id"); !ok || got != id {
				t.Fatal("path UUID was not normalized", got, ok)
			}
		})
	}
}

func TestValidateRequestID_Valid(t *testing.T) {
	validIDs := []string{
		"abc123",
		"20260316-550e8400-e29b-41d4-a716-446655440000",
		"simple-id",
		"A-B-C-123",
		strings.Repeat("a", 64), // max length
	}
	for _, id := range validIDs {
		if !ValidateRequestID(id) {
			t.Errorf("expected %q to be valid", id)
		}
	}
}

func TestValidateRequestID_Invalid(t *testing.T) {
	invalidIDs := []string{
		"",                      // empty
		strings.Repeat("a", 65), // too long
		"id with spaces",        // spaces
		"id\nwith\nnewlines",    // newlines (log injection)
		"id\r\nwith\r\nCRLF",    // CRLF injection
		"id\twith\ttabs",        // tabs
		"id\x00with\x00null",    // null bytes
		"id\x1bwith\x1besc",     // escape sequences
		"id!@#$%^&*()",          // special characters
		"id/with/slashes",       // slashes
		"id:with:colons",        // colons
	}
	for _, id := range invalidIDs {
		if ValidateRequestID(id) {
			t.Errorf("expected %q to be invalid", id)
		}
	}
}
