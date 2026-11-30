package api

import (
	"context"
	"net/http"

	"github.com/gin-gonic/gin"
)

// listResponse keeps empty plain lists bodyless and preserves populated list order.
func listResponse[T any](c *gin.Context, items []T) {
	if len(items) == 0 {
		c.Status(http.StatusNoContent)
		return
	}
	c.JSON(http.StatusOK, items)
}

// operationResponse applies the existing public error mapping before writing JSON.
func (s *Server) operationResponse(c *gin.Context, status int, value any, err error) {
	if err != nil {
		s.operationError(c, err)
		return
	}
	c.JSON(status, value)
}

// Plain application lists share pagination, error translation and empty responses.
func operationPage[T any](s *Server, param string, load func(context.Context, string, int, int) ([]T, error)) gin.HandlerFunc {
	return func(c *gin.Context) {
		limit, offset, ok := s.parsePagination(c)
		if !ok {
			return
		}
		rows, err := load(c.Request.Context(), c.Param(param), limit, offset)
		if err != nil {
			s.operationError(c, err)
			return
		}
		listResponse(c, rows)
	}
}

func (s *Server) privateOperationResponse(c *gin.Context, status int, value any, err error) {
	if err == nil {
		c.Header("Cache-Control", "no-store")
	}
	s.operationResponse(c, status, value, err)
}
