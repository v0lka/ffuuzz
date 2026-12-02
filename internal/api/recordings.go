package api

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
)

type importRequest struct {
	Sessions []model.RecordingSession `json:"sessions"`
}

type importResult = operations.ImportResult

func (s *Server) importRecordings(c *gin.Context) {
	finish, admitted := s.admitRecordingImport(c)
	if !admitted {
		return
	}
	defer finish()
	// #4: Validate Content-Type
	ct := c.ContentType()
	if ct != "" && !strings.Contains(ct, "application/json") {
		errorResponse(c, http.StatusUnsupportedMediaType, "UNSUPPORTED_MEDIA_TYPE", "Content-Type must be application/json")
		return
	}

	// #4: Check body size (10MB limit)
	if c.Request.ContentLength > maxImportBytes {
		errorResponse(c, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "request body exceeds 10MB limit")
		return
	}

	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, maxImportBytes)
	var req importRequest
	decoder := json.NewDecoder(c.Request.Body)
	if err := decoder.Decode(&req); err != nil {
		var limitErr *http.MaxBytesError
		if errors.As(err, &limitErr) {
			errorResponse(c, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "request body exceeds 10MB limit")
			return
		}
		errorResponse(c, http.StatusBadRequest, "INVALID_BODY", "invalid request body: "+err.Error())
		return
	}

	var trailing any
	if err := decoder.Decode(&trailing); err != io.EOF {
		var limitErr *http.MaxBytesError
		if errors.As(err, &limitErr) {
			errorResponse(c, http.StatusRequestEntityTooLarge, "BODY_TOO_LARGE", "request body exceeds 10MB limit")
			return
		}
		errorResponse(c, http.StatusBadRequest, "INVALID_BODY", "request must contain one JSON document")
		return
	}

	if len(req.Sessions) == 0 {
		errorResponse(c, http.StatusBadRequest, "EMPTY_SESSIONS", "sessions array is empty")
		return
	}

	s.saveImportedSessions(c, req.Sessions, importResult{})
}

// REST retains its partial-result response while sharing preparation and writes
// with MCP. The result always includes the successful and failed session counts.
func (s *Server) saveImportedSessions(c *gin.Context, sessions []model.RecordingSession, meta importResult) {
	result, err := s.recordingOps.ImportPrepared(c.Request.Context(), sessions, meta)
	if err != nil && operations.PublicError(err).Code != "PARTIAL_IMPORT" {
		s.operationError(c, err)
		return
	}
	c.JSON(http.StatusCreated, result)
}

func (s *Server) listRecordings(c *gin.Context) {
	limit, offset, ok := s.parsePagination(c)
	if !ok {
		return
	}
	sessions, err := s.recordingOps.Recordings(c.Request.Context(), recordingFilter(c), limit, offset)
	if err != nil {
		s.operationStoreError(c, "LIST_FAILED", err)
		return
	}

	listResponse(c, sessions)
}

type exportResponse struct {
	Sessions []model.RecordingSession `json:"sessions"`
}

func (s *Server) exportRecordings(c *gin.Context) {
	filter := recordingFilter(c)
	// Preserve validation before any temporary-file I/O.
	if _, err := filter.Prepare(); err != nil {
		s.operationError(c, err)
		return
	}

	// Spool complete JSON privately before publishing headers. A storage failure
	// or cancellation cannot produce a successful, silently truncated download.
	ctx, cancel := context.WithTimeout(c.Request.Context(), 2*time.Minute)
	stop := context.AfterFunc(s.streamCtx, cancel)
	defer func() { stop(); cancel() }()
	defer cancelResponseWrite(ctx, c.Writer)()
	file, err := s.exports.Create(ctx)
	if err != nil {
		s.exportError(c, err)
		return
	}
	defer func() { _ = file.Close() }()
	buffer := bufio.NewWriterSize(file, 64<<10)
	if err = s.recordingOps.WriteRecordingsExport(ctx, buffer, filter); err == nil {
		err = buffer.Flush()
	}
	if err != nil {
		s.exportError(c, err)
		return
	}
	size, err := file.Seek(0, io.SeekCurrent)
	if err == nil {
		_, err = file.Seek(0, io.SeekStart)
	}
	if err != nil {
		s.exportError(c, err)
		return
	}
	c.DataFromReader(http.StatusOK, size, "application/json; charset=utf-8", file,
		map[string]string{"Content-Disposition": `attachment; filename="recordings-export.json"`})
}

func (s *Server) getRecordingsTree(c *gin.Context) {
	tree, err := s.recordingOps.RecordingTree(c.Request.Context())
	if err != nil {
		s.operationStoreError(c, "TREE_FAILED", err)
		return
	}
	c.JSON(http.StatusOK, tree)
}

func (s *Server) getRecordingsTreePage(c *gin.Context) {
	limit, offset, ok := s.parsePagination(c)
	if !ok {
		return
	}
	page, err := s.recordingOps.RecordingTreePage(c.Request.Context(), limit, offset)
	if err != nil {
		s.operationError(c, err)
		return
	}
	c.JSON(http.StatusOK, page)
}

func (s *Server) deleteRecordingsByPrefix(c *gin.Context) {
	n, err := s.recordingOps.DeleteRecordingsByPrefix(c.Request.Context(), operations.RecordingPrefixInput{
		Scheme: c.Query("scheme"), Host: c.Query("host"), Port: c.Query("port"), PathPrefix: c.Query("path_prefix"),
	})
	if err != nil {
		s.operationError(c, err)
		return
	}
	c.JSON(http.StatusOK, deletedRecordingsView{Deleted: n})
}

func (s *Server) getRecording(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}
	includeEntries := c.DefaultQuery("include_entries", "false") == "true"
	maxBodyBytes, err := strconv.Atoi(c.DefaultQuery("max_body_bytes", "0"))
	if err != nil || maxBodyBytes < 0 {
		errorResponse(c, http.StatusBadRequest, "INVALID_BODY_LIMIT", "max_body_bytes must be a non-negative integer")
		return
	}

	sess, err := s.recordingOps.RecordingDetail(c.Request.Context(), id, includeEntries, maxBodyBytes)
	if err != nil {
		s.operationStoreError(c, "GET_FAILED", err)
		return
	}

	c.JSON(http.StatusOK, sess)
}

// Entry browsing uses strict limits instead of silently accepting malformed bounds.
func (s *Server) getRecordingEntries(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}
	values := []int{operations.RecordingEntryPageSize, 0, operations.RecordingPreviewBytes}
	for i, name := range []string{"limit", "offset", "max_body_bytes"} {
		if raw, present := c.GetQuery(name); present {
			value, err := strconv.Atoi(raw)
			if err != nil {
				errorResponse(c, http.StatusBadRequest, "INVALID_PAGINATION", "entry limits must be integers")
				return
			}
			values[i] = value
		} else if _, present := c.Request.URL.Query()[name]; present {
			errorResponse(c, http.StatusBadRequest, "INVALID_PAGINATION", "entry limits must be integers")
			return
		}
	}
	page, err := s.recordingOps.RecordingEntries(c.Request.Context(), id, values[0], values[1], values[2])
	if err != nil {
		s.operationStoreError(c, "GET_FAILED", err)
		return
	}
	c.JSON(http.StatusOK, page)
}

func (s *Server) deleteRecording(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}

	if err := s.recordingOps.DeleteRecording(c.Request.Context(), id); err != nil {
		s.operationError(c, err)
		return
	}

	c.Status(http.StatusNoContent)
}

func recordingFilter(c *gin.Context) operations.RecordingFilterInput {
	return operations.RecordingFilterInput{Scheme: c.Query("scheme"), Host: c.Query("host"), Port: c.Query("port"), PathPrefix: c.Query("path_prefix")}
}
