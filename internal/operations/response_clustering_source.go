package operations

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"mime"
	"net/http"
	"strings"
	"unicode"
	"unicode/utf8"

	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
)

// No private source field is copied to the public item without validation.
func (s *LearningService) clusterObservation(ctx context.Context, f *model.Finding, readBytes *int64) (model.ResponseClusterItem, []byte, error) {
	i := model.ResponseClusterItem{FindingID: f.ID, State: "missing", ReasonCode: "ARTIFACT_MISSING"}
	if s.cfg.Artifacts == nil {
		return i, nil, nil
	}
	a, err := s.cfg.Artifacts.GetByFindingID(ctx, f.ID)
	if err != nil {
		return i, nil, err
	}
	if a == nil {
		return i, nil, nil
	}
	exclude := func(state, code string) (model.ResponseClusterItem, []byte, error) {
		i.State = state
		i.ReasonCode = code
		return i, nil, nil
	}
	if a.FindingID != f.ID || f.ArtifactID != "" && a.ID != f.ArtifactID {
		return exclude("unavailable", "ARTIFACT_IDENTITY_MISMATCH")
	}
	// Require a verified publication receipt before any bounded file read.
	digest, e := hex.DecodeString(a.SHA256)
	if ValidateID(a.ID) != nil || a.State != "READY" || e != nil || len(digest) != 32 || a.SizeBytes <= 0 {
		return exclude("unavailable", "ARTIFACT_UNVERIFIED")
	}
	i.ArtifactID = a.ID
	i.ArtifactSHA256 = strings.ToLower(a.SHA256)
	if a.SizeBytes > clusterArtifactBytes {
		return exclude("unsupported", "ARTIFACT_SIZE_LIMIT")
	}
	// Include the reader's single sentinel byte even if a file grows after stat.
	if *readBytes+a.SizeBytes+1 > clusterReadBytes {
		return exclude("unavailable", "READ_BUDGET")
	}
	*readBytes += a.SizeBytes + 1
	data, err := readPublishedArtifactDataLimit(ctx, s.cfg.ArtifactDir, *a, clusterArtifactBytes)
	if err != nil {
		if ctx.Err() != nil {
			return i, nil, ctx.Err()
		}
		return exclude("unavailable", "ARTIFACT_UNAVAILABLE")
	}
	var p model.ArtifactPayload
	if json.Unmarshal(data, &p) != nil {
		return exclude("unavailable", "INVALID_ARTIFACT")
	}
	if p.FindingID != f.ID || p.CampaignID != f.CampaignID {
		return exclude("unavailable", "ARTIFACT_IDENTITY_MISMATCH")
	}
	index := f.Details.ExchangeIndex
	if p.MatchedExchangeIndex != nil {
		index = *p.MatchedExchangeIndex
	}
	if index < 0 || index >= len(p.Session.Entries) {
		return exclude("missing", "MATCHED_RESPONSE_MISSING")
	}
	ex := p.Session.Entries[index]
	i.Source = "artifact.session.entries.response"
	// A reduced request never inherits a historical original response as its own.
	if m := p.Minimization; m != nil && m.Info != nil && m.Info.Changed {
		return exclude("unsupported", "MINIMIZED_RESPONSE_UNAVAILABLE")
	}
	i.ExchangeIndex = &index
	if ex.Response.Status < 100 || ex.Response.Status > 599 {
		return exclude("missing", "RESPONSE_MISSING")
	}
	if ex.Response.BodyTruncated {
		return exclude("truncated", "BODY_TRUNCATED")
	}
	if len(ex.Response.BodyB64) > base64.StdEncoding.EncodedLen(ml.MaxBodyBytes) {
		return exclude("truncated", "BODY_SIZE_LIMIT")
	}
	body, err := base64.StdEncoding.DecodeString(ex.Response.BodyB64)
	if err != nil {
		return exclude("unsupported", "INVALID_BODY_ENCODING")
	}
	i.CapturedBytes = len(body)
	if len(body) > ml.MaxBodyBytes {
		return exclude("truncated", "BODY_SIZE_LIMIT")
	}
	if len(body) == 0 {
		return exclude("insufficient_data", "EMPTY_BODY")
	}
	if !clusterText(ex.Response.Headers, body) {
		return exclude("unsupported", "NON_TEXT_BODY")
	}
	i.State = "ready"
	i.ReasonCode = ""
	return i, body, nil
}

func clusterText(headers map[string][]string, body []byte) bool {
	if !utf8.Valid(body) {
		return false
	}
	for _, r := range string(body) {
		if unicode.IsControl(r) && r != '\n' && r != '\r' && r != '\t' {
			return false
		}
	}
	contentType := ""
	for key, values := range headers {
		if strings.EqualFold(key, "Content-Encoding") {
			for _, v := range values {
				if v != "" && !strings.EqualFold(strings.TrimSpace(v), "identity") {
					return false
				}
			}
		}
		if strings.EqualFold(key, "Content-Type") {
			if len(values) != 1 || contentType != "" {
				return false
			}
			contentType = values[0]
		}
	}
	if contentType == "" {
		contentType = http.DetectContentType(body)
	}
	t, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return false
	}
	if charset := strings.ToLower(params["charset"]); charset != "" && charset != "utf-8" && charset != "us-ascii" {
		return false
	}
	return strings.HasPrefix(t, "text/") || t == "application/json" || strings.HasSuffix(t, "+json") || t == "application/xml" || strings.HasSuffix(t, "+xml") || t == "application/javascript" || t == "application/x-www-form-urlencoded"
}
