package api

import (
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"

	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/operations"
)

// A JSON bundle carries virtual filenames and their explicitly supplied imports.
// Streaming decode uses no upload directory or temporary files.
func (s *Server) importProto(c *gin.Context) {
	if c.ContentType() != "application/json" {
		errorResponse(c, 415, "INVALID_CONTENT_TYPE", "expected application/json with a files array")
		return
	}
	var in grpcschema.Input
	if !bindStrictJSON(c, &in, grpcschema.MaxJSONBytes, "expected one protobuf JSON bundle with a files array", "protobuf JSON bundle exceeds 4 MiB") {
		return
	}
	result, err := s.gRPCOps.ImportProto(c.Request.Context(), in)
	if err != nil {
		s.operationError(c, err)
		return
	}
	c.Header("Cache-Control", "no-store")
	status := http.StatusOK
	if result.Created {
		status = http.StatusCreated
	}
	c.JSON(status, result)
}

// Both transports submit the same idempotent job; no HTTP retry resends an RPC.
func (s *Server) replayGRPC(c *gin.Context) {
	if c.ContentType() != "application/json" {
		errorResponse(c, 415, "INVALID_CONTENT_TYPE", "expected application/json")
		return
	}
	var in operations.GRPCReplayAction
	if !bindStrictJSON(c, &in, operations.MaxGRPCReplayInputBytes, "expected one gRPC replay JSON request", "gRPC replay JSON exceeds 8 MiB") {
		return
	}
	result, err := s.gRPCOps.StartGRPCReplay(c.Request.Context(), in)
	s.privateOperationResponse(c, http.StatusAccepted, result, err)
}

// Parse pagination strictly; invalid parameters must not silently widen a view.
func (s *Server) getGRPCSchema(c *gin.Context) {
	limit, errLimit := strconv.Atoi(c.DefaultQuery("limit", "20"))
	offset, errOffset := strconv.Atoi(c.DefaultQuery("offset", "0"))
	if errLimit != nil || errOffset != nil || operations.ValidatePage(limit, offset) != nil {
		errorResponse(c, 400, "INVALID_PAGE", "limit must be 1–50 and offset 0–1000000")
		return
	}
	view, err := s.gRPCOps.GRPCSchema(c.Request.Context(), c.Param("id"), limit, offset)
	s.privateOperationResponse(c, http.StatusOK, view, err)
}
