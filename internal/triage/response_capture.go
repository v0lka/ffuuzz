package triage

import (
	"encoding/base64"
	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"mime"
	"strings"
)

const maxReplayCaptureBytes = 8 << 10

func captureResponse(r model.ExchangeResult) *model.ResponseCapture {
	if !r.RequestSent || r.StatusCode < 100 || r.StatusCode > 599 {
		return nil
	}
	data := r.RespBody[:min(len(r.RespBody), maxReplayCaptureBytes)]
	return &model.ResponseCapture{BodyB64: base64.StdEncoding.EncodeToString(data), CapturedBytes: len(data), ObservedBytes: len(r.RespBody), Complete: anomaly.CompleteResponse(r), Truncated: r.BodyTruncated || len(data) < len(r.RespBody) || !anomaly.CompleteResponse(r), HeaderCount: len(r.RespHeaders), ContentType: safeContentType(r.RespHeaders.Get("Content-Type"))}
}

func safeContentType(value string) string {
	t, _, err := mime.ParseMediaType(value)
	if err != nil {
		return "unknown"
	}
	switch strings.ToLower(t) {
	case "application/json", "application/problem+json":
		return "json"
	case "text/plain":
		return "text"
	case "text/html":
		return "html"
	case "application/xml", "text/xml":
		return "xml"
	case "application/octet-stream":
		return "binary"
	default:
		return "other"
	}
}

func applyCapture(s *model.EvidenceSample, c *model.ResponseCapture) {
	if c == nil {
		return
	}
	s.ObservedBytes, s.HeaderCount, s.ResponseComplete = &c.ObservedBytes, &c.HeaderCount, &c.Complete
	s.ContentType = "unknown"
	switch c.ContentType {
	case "json", "text", "html", "xml", "binary", "other":
		s.ContentType = c.ContentType
	}
	s.Body = evidenceBody(c.BodyB64, c.Truncated || !c.Complete)
	if c.CapturedBytes == 0 && c.BodyB64 == "" {
		s.Body.State = "empty"
	}
	// Keep a 60-sample projection below the common provider input budget.
	if len(s.Body.JSONShape) > 1024 {
		s.Body.JSONShape = ""
		s.Body.State = "shape_limit"
	}
}
