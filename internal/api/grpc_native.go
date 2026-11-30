package api

import (
	"encoding/json"
	"net/http"
	"strconv"

	"ffuuzz/internal/operations"
	"github.com/gin-gonic/gin"
)

// Native actions share strict bounded JSON decoding and application validation.
func grpcAction[I any](s *Server, fn func(*gin.Context, I) (any, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.ContentType() != "application/json" {
			errorResponse(c, 415, "INVALID_CONTENT_TYPE", "expected application/json")
			return
		}
		var in I
		if !bindStrictJSON(c, &in, operations.MaxGRPCReplayInputBytes, "expected one gRPC action JSON request", "gRPC action JSON exceeds 8 MiB") {
			return
		}
		out, err := fn(c, in)
		s.privateOperationResponse(c, http.StatusAccepted, out, err)
	}
}

// grpcDetailHandler binds one native resource kind.
func (s *Server) grpcDetailHandler(kind string) gin.HandlerFunc {
	return func(c *gin.Context) {
		raw := c.DefaultQuery("raw", "false")
		if raw != "false" && raw != "true" {
			errorResponse(c, 400, "INVALID_RAW", "raw must be true or false")
			return
		}
		out, err := s.gRPCOps.GRPCDetail(c.Request.Context(), kind, c.Param("id"), raw == "true")
		if err != nil {
			s.operationError(c, err)
			return
		}
		data, err := json.Marshal(out)
		if err != nil {
			s.operationError(c, err)
			return
		}
		if len(data) > operations.MaxOutputBytes {
			errorResponse(c, 413, "OUTPUT_TOO_LARGE", "gRPC detail exceeds preview limit")
			return
		}
		c.Header("Cache-Control", "no-store")
		c.Data(http.StatusOK, "application/json", data)
	}
}

// grpcDiscoveryHandler binds existing bounded action validation.
func (s *Server) grpcDiscoveryHandler() gin.HandlerFunc {
	return grpcAction(s, func(c *gin.Context, in operations.GRPCDiscoveryAction) (any, error) {
		return s.gRPCOps.DiscoverGRPC(c.Request.Context(), in)
	})
}

// grpcStartHandler binds existing bounded action validation.
func (s *Server) grpcStartHandler() gin.HandlerFunc {
	return grpcAction(s, func(c *gin.Context, in operations.GRPCCampaignAction) (any, error) {
		return s.gRPCOps.StartGRPCCampaign(c.Request.Context(), in)
	})
}

// grpcStopHandler binds existing bounded action validation.
func (s *Server) grpcStopHandler() gin.HandlerFunc {
	return grpcAction(s, func(c *gin.Context, in operations.GRPCStopAction) (any, error) {
		if err := validateGRPCPathID(c, in.ID); err != nil {
			return nil, err
		}
		in.ID = c.Param("id")
		return s.gRPCOps.StopGRPCCampaign(c.Request.Context(), in)
	})
}

// grpcReproduceHandler binds existing bounded action validation.
func (s *Server) grpcReproduceHandler() gin.HandlerFunc {
	return grpcAction(s, func(c *gin.Context, in operations.GRPCIDAction) (any, error) {
		if err := validateGRPCPathID(c, in.ID); err != nil {
			return nil, err
		}
		in.ID = c.Param("id")
		return s.gRPCOps.ReproduceGRPC(c.Request.Context(), in)
	})
}

// grpcReplayRecordingHandler binds existing bounded action validation.
func (s *Server) grpcReplayRecordingHandler() gin.HandlerFunc {
	return grpcAction(s, func(c *gin.Context, in operations.GRPCRecordingAction) (any, error) {
		if err := validateGRPCPathID(c, in.ID); err != nil {
			return nil, err
		}
		in.ID = c.Param("id")
		return s.gRPCOps.ReplayGRPCRecording(c.Request.Context(), in)
	})
}

// Compare identities while retaining the original path spelling in receipt arguments.
func validateGRPCPathID(c *gin.Context, body string) error {
	if body == "" {
		return nil
	}
	path, err := operations.NormalizeID(c.Param("id"))
	if err != nil {
		return err
	}
	id, err := operations.NormalizeID(body)
	if err != nil {
		return err
	}
	if id != path {
		return operations.Fail("INVALID_ID", "body ID differs from path", operations.KindInvalid)
	}
	return nil
}

// grpcObjectHandler binds one native resource kind.
func (s *Server) grpcObjectHandler(kind string) gin.HandlerFunc {
	return func(c *gin.Context) {
		out, err := s.gRPCOps.GRPCObject(c.Request.Context(), kind, c.Param("id"))
		s.grpcRead(c, out, err)
	}
}

// grpcListHandler binds one native resource kind.
func (s *Server) grpcListHandler(kind string) gin.HandlerFunc {
	return func(c *gin.Context) {
		limit, e1 := strconv.Atoi(c.DefaultQuery("limit", "20"))
		offset, e2 := strconv.Atoi(c.DefaultQuery("offset", "0"))
		if e1 != nil || e2 != nil || limit < 1 || limit > 50 || offset < 0 || offset > 1000000 {
			errorResponse(c, 400, "INVALID_PAGE", "limit must be 1–50 and offset 0–1000000")
			return
		}
		out, err := s.gRPCOps.ListGRPC(c.Request.Context(), operations.GRPCPage{Kind: kind, CampaignID: c.Query("campaign_id"), Limit: limit, Offset: offset})
		s.grpcRead(c, out, err)
	}
}

// Apply the same preview byte budget as MCP after removing private evidence.
func (s *Server) grpcRead(c *gin.Context, out any, err error) {
	if err != nil {
		s.operationError(c, err)
		return
	}
	data, err := operations.SanitizeJSON(out)
	if err != nil {
		s.operationError(c, err)
		return
	}
	if len(data) > operations.MaxOutputBytes {
		errorResponse(c, 413, "OUTPUT_TOO_LARGE", "request a smaller page")
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Data(http.StatusOK, "application/json", data)
}
