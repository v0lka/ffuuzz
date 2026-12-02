package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"

	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/operations"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// ExportCampaignReport downloads one complete snapshot through the shared service.
func (s *Server) exportCampaignReport(c *gin.Context) {
	s.exportProtocolCampaignReport(c, "http")
}

// Native routes select the protocol explicitly while sharing strict options.
func (s *Server) exportGRPCCampaignReport(c *gin.Context) {
	s.exportProtocolCampaignReport(c, "grpc")
}

func (s *Server) exportProtocolCampaignReport(c *gin.Context, protocol string) {
	id, ok := requireUUIDParam(c, "id")
	if !ok {
		return
	}
	// Accepted UUID spellings map to one database identity and download filename.
	canonicalID, _ := uuid.Parse(id)
	id = canonicalID.String()
	var options findingreport.CampaignOptions
	if c.Request.Method == http.MethodPost {
		// Only one small JSON options object is accepted; no template code or paths.
		c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 8<<10)
		decoder := json.NewDecoder(c.Request.Body)
		decoder.DisallowUnknownFields()
		var decoded *findingreport.CampaignOptions
		if err := decoder.Decode(&decoded); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				errorResponse(c, 413, "REPORT_OPTIONS_TOO_LARGE", "report options exceed 8 KiB")
			} else {
				errorResponse(c, 400, "INVALID_REPORT_OPTIONS", "expected a report options object")
			}
			return
		}
		if decoded == nil {
			errorResponse(c, 400, "INVALID_REPORT_OPTIONS", "expected a report options object")
			return
		}
		options = *decoded
		if err := decoder.Decode(new(any)); err != io.EOF {
			errorResponse(c, 400, "INVALID_REPORT_OPTIONS", "expected one JSON document")
			return
		}
	} else {
		// Reject mistyped or repeated options instead of silently changing the report.
		if len(c.Request.URL.RawQuery) > 8<<10 {
			errorResponse(c, 413, "REPORT_OPTIONS_TOO_LARGE", "report options exceed 8 KiB")
			return
		}
		values, err := url.ParseQuery(c.Request.URL.RawQuery)
		if err != nil {
			errorResponse(c, 400, "INVALID_REPORT_OPTIONS", "invalid query options")
			return
		}
		for key, values := range values {
			if len(values) != 1 || (key != "format" && key != "preset" && key != "sections" && key != "artifact_mode" && key != "title" && key != "author") {
				errorResponse(c, 400, "INVALID_REPORT_OPTIONS", "unknown or repeated report option")
				return
			}
		}
		options.Format, options.Preset = values.Get("format"), values.Get("preset")
		options.ArtifactMode, options.Title, options.Author = values.Get("artifact_mode"), values.Get("title"), values.Get("author")
		if values.Has("sections") {
			options.Sections = strings.Split(values.Get("sections"), ",")
		}
	}
	out, err := s.reportOps.CampaignReport(c.Request.Context(), operations.CampaignReportInput{CampaignID: id, Protocol: protocol, Options: options, AllowRawArtifacts: true})
	if err != nil {
		s.operationError(c, err)
		return
	}
	// Downloads are inert, private responses with a fixed UUID-based filename.
	data, err := out.ContentBytes()
	if err != nil {
		s.operationError(c, err)
		return
	}
	extension := out.Format
	if extension == "markdown" {
		extension = "md"
	}
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Security-Policy", "sandbox; default-src 'none'; style-src 'unsafe-inline'")
	c.Header("Content-Disposition", `attachment; filename="ffuuzz-`+id+`.`+extension+`"`)
	// REST sends decoded PDF bytes; JSON transports keep the base64 envelope.
	mime := out.MIMEType
	if out.Encoding == "" {
		mime += "; charset=utf-8"
	}
	c.Data(http.StatusOK, mime, data)
}
