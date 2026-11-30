package api

import (
	"errors"
	"io"
	"net/http"
	"strings"

	"ffuuzz/internal/operations"
	"github.com/gin-gonic/gin"
)

const maxImportBytes = 10 << 20

// File bytes and the multipart envelope have separate, explicit budgets.
const maxImportUploadBytes = maxImportBytes + (64 << 10)

// readImportUpload streams a single file and bounded options without temporary
// files. MaxBytesReader also enforces the limit for unknown/chunked lengths.
func readImportUpload(c *gin.Context, option string) ([]byte, string, bool) {
	if c.ContentType() != "multipart/form-data" {
		errorResponse(c, http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE", "Content-Type must be multipart/form-data")
		return nil, "", false
	}
	if c.Request.ContentLength > maxImportUploadBytes {
		errorResponse(c, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "multipart upload exceeds its total size limit")
		return nil, "", false
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxImportUploadBytes)
	reader, err := c.Request.MultipartReader()
	if err != nil {
		errorResponse(c, http.StatusBadRequest, "INVALID_UPLOAD", "invalid multipart upload")
		return nil, "", false
	}
	var data []byte
	var value string
	seen := make(map[string]bool)
	fail := func(err error) {
		var limitErr *http.MaxBytesError
		if errors.As(err, &limitErr) {
			errorResponse(c, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "multipart upload exceeds its total size limit")
		} else {
			errorResponse(c, http.StatusBadRequest, "INVALID_UPLOAD", "invalid multipart upload")
		}
	}
	for {
		part, err := reader.NextPart()
		if err == io.EOF {
			break
		}
		if err != nil {
			fail(err)
			return nil, "", false
		}
		name := part.FormName()
		if (name != "file" && name != option) || seen[name] || (name == "file" && part.FileName() == "") || (name == option && part.FileName() != "") {
			_ = part.Close()
			errorResponse(c, http.StatusBadRequest, "INVALID_UPLOAD", "expected one file and an optional "+option+" field")
			return nil, "", false
		}
		seen[name] = true
		limit := int64(maxImportBytes)
		if name == option {
			limit = 16 << 10
		}
		content, err := io.ReadAll(io.LimitReader(part, limit+1))
		_ = part.Close()
		if err != nil {
			fail(err)
			return nil, "", false
		}
		if int64(len(content)) > limit {
			errorResponse(c, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "upload field exceeds its size limit")
			return nil, "", false
		}
		if name == "file" {
			data = content
		} else {
			value = string(content)
		}
	}
	if !seen["file"] || len(data) == 0 {
		errorResponse(c, http.StatusBadRequest, "EMPTY_FILE", "a nonempty file is required")
		return nil, "", false
	}
	return data, strings.TrimSpace(value), true
}

func (s *Server) importHAR(c *gin.Context) {
	finish, admitted := s.admitRecordingImport(c)
	if !admitted {
		return
	}
	defer finish()
	data, exclude, ok := readImportUpload(c, "exclude_patterns")
	if !ok {
		return
	}
	patterns := strings.FieldsFunc(exclude, func(r rune) bool { return r == '\n' || r == '\r' || r == ',' })
	if len(patterns) > 64 {
		errorResponse(c, http.StatusBadRequest, "INVALID_OPTIONS", "at most 64 exclude patterns are allowed")
		return
	}
	for _, p := range patterns {
		if len(p) > 2048 {
			errorResponse(c, http.StatusBadRequest, "INVALID_OPTIONS", "exclude patterns must not exceed 2048 bytes")
			return
		}
	}
	sessions, meta, err := operations.PrepareImportContext(c.Request.Context(), operations.ImportInput{Format: "har", Data: string(data), ExcludePatterns: patterns})
	if err != nil {
		s.operationError(c, err)
		return
	}
	s.saveImportedSessions(c, sessions, meta)
}

func (s *Server) importOpenAPI(c *gin.Context) {
	finish, admitted := s.admitRecordingImport(c)
	if !admitted {
		return
	}
	defer finish()
	data, baseURL, ok := readImportUpload(c, "base_url")
	if !ok {
		return
	}
	sessions, meta, err := operations.PrepareImportContext(c.Request.Context(), operations.ImportInput{Format: "openapi", Data: string(data), BaseURL: baseURL})
	if err != nil {
		s.operationError(c, err)
		return
	}
	s.saveImportedSessions(c, sessions, meta)
}
