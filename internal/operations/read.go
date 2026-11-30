package operations

import (
	"context"
	"encoding/json"
	"errors"
	"ffuuzz/internal/artifactio"
	"path/filepath"

	"ffuuzz/internal/model"
)

func (s *FindingService) ListFindings(ctx context.Context, f FindingFilter) (FindingPage, error) {
	f, since, err := NormalizeFilter(f)
	if err != nil {
		return FindingPage{}, err
	}
	rows, err := s.queryFindings(ctx, f, since, f.Limit+1)
	if err != nil {
		return FindingPage{}, err
	}
	page := FindingPage{Findings: []model.Finding{}, Redacted: true}
	size := 0
	for i, row := range rows {
		if i == f.Limit {
			page.Partial = true
			next := f.Offset + i
			if ValidatePage(f.Limit, next) == nil {
				page.NextOffset = &next
			}
			break
		}
		safe, err := SanitizeFinding(row)
		if err != nil {
			return page, err
		}
		b, _ := json.Marshal(safe)
		if size+len(b) > MaxOutputBytes/2 {
			if i == 0 {
				return page, Fail("OUTPUT_TOO_LARGE", "finding exceeds preview limit", KindTooLarge)
			}
			next := f.Offset + i
			page.Partial = true
			if ValidatePage(f.Limit, next) == nil {
				page.NextOffset = &next
			}
			break
		}
		page.Findings = append(page.Findings, safe)
		size += len(b)
	}
	return page, nil
}

type TreePage struct {
	Entries     []model.TreeEntry `json:"entries"`
	Origins     []EndpointOrigin  `json:"origins"`
	Partial     bool              `json:"partial"`
	CountsScope string            `json:"counts_scope"`
	NextOffset  *int              `json:"next_offset,omitempty"`
}

func (s *RecordingService) Tree(ctx context.Context, limit, offset int) (TreePage, error) {
	p, err := s.readTreePage(ctx, limit, offset)
	if err != nil {
		return TreePage{}, err
	}
	tree, err := BuildRecordingTree(ctx, p.Entries)
	if err != nil {
		return TreePage{}, err
	}
	p.Origins = endpointOrigins(tree)
	return p, nil
}

// Fetch one bounded page; each transport builds only its own projection.
func (s *RecordingService) readTreePage(ctx context.Context, limit, offset int) (TreePage, error) {
	limit, err := normalizePage(limit, offset)
	if err != nil {
		return TreePage{}, err
	}
	if s.cfg.Recordings == nil {
		return TreePage{}, Fail("UNAVAILABLE", "recording storage unavailable", KindUnavailable)
	}
	var rows []model.TreeEntry
	if bounded, ok := s.cfg.Recordings.(interface {
		GetTreePage(context.Context, int, int) ([]model.TreeEntry, error)
	}); ok {
		rows, err = bounded.GetTreePage(ctx, limit+1, offset)
	} else {
		return TreePage{}, Fail("UNAVAILABLE", "bounded recording tree unavailable", KindUnavailable)
	}
	if err != nil {
		return TreePage{}, err
	}
	p := TreePage{Entries: rows}
	if p.Entries == nil {
		p.Entries = []model.TreeEntry{}
	}
	if len(rows) > limit {
		// Omitted rows stay explicit even when the offset cap prevents continuation.
		p.Partial = true
		next := offset + limit
		if ValidatePage(limit, next) == nil {
			p.NextOffset = &next
		}
		p.Entries = rows[:limit]
	}
	p.Partial = p.Partial || offset > 0
	p.CountsScope = "page"
	return p, nil
}

type ArtifactView struct {
	Available      bool                   `json:"available"`
	State          string                 `json:"state"`
	Redacted       bool                   `json:"redacted"`
	Payload        *model.ArtifactPayload `json:"payload,omitempty"`
	TotalExchanges int                    `json:"total_exchanges"`
	PreviewOffset  int                    `json:"preview_offset"`
	BodiesOmitted  bool                   `json:"bodies_omitted"`
}

// REST downloads and model-facing previews enforce the same publication state
// and digest. Empty legacy state/digest remain readable for existing evidence.
func ReadPublishedArtifactData(ctx context.Context, dir string, a model.Artifact) ([]byte, error) {
	return readPublishedArtifactDataLimit(ctx, dir, a, artifactio.MaxBytes)
}

// Callers processing smaller local corpora enforce the bound before file reads.
func readPublishedArtifactDataLimit(ctx context.Context, dir string, a model.Artifact, limit int64) ([]byte, error) {
	if a.State != "" && a.State != "READY" {
		return nil, Fail("ARTIFACT_UNAVAILABLE", "artifact publication is incomplete or failed", KindUnprocessable)
	}
	if !filepath.IsLocal(a.FilePath) {
		return nil, Fail("INVALID_PATH", "artifact path is invalid", KindInvalid)
	}
	data, err := artifactio.ReadVerifiedLimit(ctx, dir, a.FilePath, a.SizeBytes, a.SHA256, limit)
	if err != nil {
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return nil, err
		}
		return nil, Fail("ARTIFACT_UNAVAILABLE", "artifact is unavailable or unsupported", KindUnprocessable)
	}
	return data, nil
}
func parseArtifactPayload(data []byte) (*model.ArtifactPayload, error) {
	var p model.ArtifactPayload
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, Fail("INVALID_ARTIFACT", "artifact is invalid", KindUnprocessable)
	}
	return &p, nil
}
func (s *FindingService) Artifact(ctx context.Context, findingID string) (*ArtifactView, error) {
	findingID, err := NormalizeID(findingID)
	if err != nil {
		return nil, err
	}
	out := &ArtifactView{Redacted: true, State: "missing"}
	a, err := s.findingArtifact(ctx, findingID)
	if err != nil {
		return nil, err
	}
	if a == nil {
		return out, nil
	}
	if a.State != "" && a.State != "READY" {
		out.State = a.State
		return out, nil
	}
	data, err := ReadPublishedArtifactData(ctx, s.cfg.ArtifactDir, *a)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		out.State = "ARTIFACT_UNAVAILABLE"
		return out, nil
	}
	raw, err := parseArtifactPayload(data)
	if err != nil {
		out.State = "INVALID_ARTIFACT"
		return out, nil
	}
	// Keep only the matched request and immediate context; omitted bytes are
	// visible to consumers through Redacted, never presented as exact replay data.
	out.TotalExchanges = len(raw.Session.Entries)
	out.BodiesOmitted = true
	if len(raw.Session.Entries) > 8 {
		start := 0
		if raw.MatchedExchangeIndex != nil && *raw.MatchedExchangeIndex >= 0 && *raw.MatchedExchangeIndex < len(raw.Session.Entries) {
			start = *raw.MatchedExchangeIndex - 3
			if start < 0 {
				start = 0
			}
		}
		end := start + 8
		if end > len(raw.Session.Entries) {
			end = len(raw.Session.Entries)
		}
		raw.Session.Entries = raw.Session.Entries[start:end]
		out.PreviewOffset = start
		if raw.MatchedExchangeIndex != nil {
			*raw.MatchedExchangeIndex -= start
		}
	}
	raw.TimeoutControlSession = nil
	raw.ServerErrorControlSession = nil
	raw.FormalControlSession = nil
	raw.ML = nil
	raw.MLScore = model.SafeMLScore(raw.MLScore)
	raw.MutationTrace = nil
	// A reduced artifact also retains full original inputs for local replay.
	// They must not bypass the model-facing eight-exchange preview limit.
	if raw.Minimization != nil {
		raw.Minimization.OriginalSession = model.RecordingSession{}
		raw.Minimization.OriginalControlSession = model.RecordingSession{}
		raw.Minimization.OriginalsOmitted = true
	}
	data, err = SanitizeJSON(raw)
	if err != nil {
		return nil, err
	}
	if len(data) > MaxOutputBytes/2 {
		out.State = "preview_limit"
		return out, nil
	}
	var safe model.ArtifactPayload
	if err := json.Unmarshal(data, &safe); err != nil {
		return nil, err
	}
	out.Available = true
	out.State = "available"
	out.Payload = &safe
	return out, nil
}

type FindingDetail struct {
	Finding  model.Finding `json:"finding"`
	Artifact *ArtifactView `json:"artifact"`
}

func (s *FindingService) FindingDetail(ctx context.Context, id string) (*FindingDetail, error) {
	f, err := s.Finding(ctx, id)
	if err != nil {
		return nil, err
	}
	safe, err := SanitizeFinding(*f)
	if err != nil {
		return nil, err
	}
	a, err := s.Artifact(ctx, id)
	if err != nil {
		return nil, err
	}
	return &FindingDetail{Finding: safe, Artifact: a}, nil
}
func (s *RecordingService) Recording(ctx context.Context, id string) (*model.RecordingSession, error) {
	// Preview is a storage projection, not truncation after loading an endpoint history.
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	reader, ok := s.cfg.Recordings.(interface {
		Preview(context.Context, string, int) (*model.RecordingSession, error)
	})
	if !ok {
		return nil, Fail("UNAVAILABLE", "bounded recording preview unavailable", KindUnavailable)
	}
	r, err := reader.Preview(ctx, id, 8)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, Fail("NOT_FOUND", "recording not found", KindNotFound)
	}
	b, err := SanitizeJSON(r)
	if err != nil {
		return nil, err
	}
	if len(b) > MaxOutputBytes {
		return nil, Fail("OUTPUT_TOO_LARGE", "recording exceeds preview limit", KindTooLarge)
	}
	var safe model.RecordingSession
	err = json.Unmarshal(b, &safe)
	return &safe, err
}
