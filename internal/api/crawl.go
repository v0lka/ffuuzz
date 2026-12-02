package api

import (
	"encoding/json"
	"io"
	"net/http"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/gin-gonic/gin"
)

func (s *Server) startCrawl(c *gin.Context) {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 12<<20)
	decoder := json.NewDecoder(c.Request.Body)
	decoder.DisallowUnknownFields()
	var cfg model.CrawlConfig
	if err := decoder.Decode(&cfg); err != nil {
		requestJSONError(c, err, "INVALID_CRAWL", "invalid crawl configuration", "crawl configuration exceeds 12 MiB")
		return
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		requestJSONError(c, err, "INVALID_CRAWL", "expected one JSON document", "crawl configuration exceeds 12 MiB")
		return
	}
	// One transport-independent command owns acceptance and retry identity.
	key, ok := operationRequestKey(c)
	if !ok {
		return
	}
	result, err := s.crawlOps.SubmitCrawlStart(c.Request.Context(), operations.CrawlAction{Config: cfg, RequestKey: key})
	s.operationAcceptanceResponse(c, result, err)
}

func (s *Server) getCrawlStatus(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}
	job, err := s.crawlOps.Crawl(c.Request.Context(), id)
	if err != nil {
		s.operationStoreError(c, "GET_FAILED", err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(200, job)
}

func (s *Server) stopCrawl(c *gin.Context) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}
	job, err := s.crawlOps.StopCrawl(c.Request.Context(), id)
	if err != nil {
		s.operationStoreError(c, "STOP_FAILED", err)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(200, job)
}
