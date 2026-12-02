package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"ffuuzz/internal/model"
	"github.com/gin-gonic/gin"
)

type responseClusterRequest struct {
	FindingIDs []string `json:"finding_ids,omitempty"`
	Clusters   *int     `json:"clusters,omitempty"`
	Seed       *int64   `json:"seed,omitempty"`
}

// Local clustering completes synchronously and never depends on LLM settings.
func (s *Server) clusterResponses(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 16<<10)
	var in *responseClusterRequest
	dec := json.NewDecoder(c.Request.Body)
	dec.DisallowUnknownFields()
	decodeErr := dec.Decode(&in)
	if errors.Is(decodeErr, io.EOF) {
		in = &responseClusterRequest{}
	}
	if decodeErr != nil && !errors.Is(decodeErr, io.EOF) || in == nil {
		errorResponse(c, 400, "INVALID_BODY", "a valid clustering selection JSON object is required")
		return
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		errorResponse(c, 400, "INVALID_BODY", "only one JSON object is allowed")
		return
	}
	selection := model.ResponseClusterInput{FindingIDs: in.FindingIDs, Seed: in.Seed}
	if in.Clusters != nil {
		if *in.Clusters < 2 || *in.Clusters > 8 {
			errorResponse(c, 422, "INVALID_CLUSTER_CONFIG", "clusters must be 2–8 when supplied")
			return
		}
		selection.Clusters = *in.Clusters
	}
	r, err := s.learningOps.ClusterResponses(c.Request.Context(), c.Param("id"), selection)
	s.operationResponse(c, http.StatusCreated, r, err)
}
func (s *Server) getResponseCluster(c *gin.Context) {
	r, err := s.learningOps.ResponseCluster(c.Request.Context(), c.Param("run_id"))
	s.operationResponse(c, http.StatusOK, r, err)
}
