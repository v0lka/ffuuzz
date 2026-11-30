package operations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
	"github.com/google/uuid"
)

type LearningStore interface {
	AddReview(context.Context, string, model.FindingReview, int) error
	ListReviews(context.Context, string, int, int) ([]model.FindingReview, error)
	ListReviewed(context.Context, string, int, int) ([]model.FindingReview, error)
}

func (s *LearningService) FindingFeatures(ctx context.Context, id string) (*model.FindingFeatures, error) {
	e, err := s.findings.FindingEvidence(ctx, id)
	if err != nil {
		return nil, err
	}
	return triage.ExtractFeaturesV2(e), nil
}

type ReviewInput struct {
	Label            string `json:"label"`
	Priority         *int   `json:"priority,omitempty"`
	Reviewer         string `json:"reviewer"`
	Reason           string `json:"reason"`
	ExpectedRevision *int   `json:"expected_revision"`
}

func (s *LearningService) ReviewFinding(ctx context.Context, id string, in ReviewInput) (*model.FindingReview, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	f, err := s.findings.Finding(ctx, id)
	if err != nil {
		return nil, err
	}
	if s.cfg.Learning == nil {
		return nil, Fail("UNAVAILABLE", "review storage is unavailable", KindUnavailable)
	}
	in.Reviewer, in.Reason = strings.TrimSpace(in.Reviewer), strings.TrimSpace(in.Reason)
	if in.Label != "true_positive" && in.Label != "false_positive" && in.Label != "unknown" {
		return nil, Fail("INVALID_LABEL", "label must be true_positive, false_positive or unknown", KindUnprocessable)
	}
	// Human review priority is optional and never changes formal severity.
	if in.Priority != nil && (*in.Priority < 0 || *in.Priority > 3 || in.Label == "unknown") {
		return nil, Fail("INVALID_PRIORITY", "priority must be 0–3 with an explicit positive or negative label", KindUnprocessable)
	}
	if in.ExpectedRevision == nil || *in.ExpectedRevision < 0 || *in.ExpectedRevision > 1000000000 {
		return nil, Fail("INVALID_REVISION", "expected_revision is required and must be nonnegative", KindUnprocessable)
	}
	if in.Reviewer == "" || len(in.Reviewer) > 128 || len(in.Reason) > 2048 || !utf8.ValidString(in.Reviewer) || !utf8.ValidString(in.Reason) || strings.IndexFunc(in.Reviewer, unicode.IsControl) >= 0 {
		return nil, Fail("INVALID_REVIEW", "reviewer must contain 1–128 bytes; reason at most 2048 bytes", KindUnprocessable)
	}
	r := model.FindingReview{ID: uuid.NewString(), FindingID: id, Revision: *in.ExpectedRevision + 1, Label: in.Label, Priority: in.Priority, Reviewer: in.Reviewer, Reason: in.Reason, CreatedAt: time.Now().UTC()}
	if in.Label != "unknown" {
		e, evidenceErr := s.findings.findingEvidence(ctx, f)
		if evidenceErr != nil {
			return nil, evidenceErr
		}
		if e.State != "ready" {
			return nil, Fail("INSUFFICIENT_EVIDENCE", "a labeled example requires a candidate observation", KindUnprocessable)
		}
		r.Features = triage.ExtractFeaturesV2(e)
		r.InputSHA256 = r.Features.InputSHA256
		// Group across campaigns and methods by normalized endpoint, never by
		// random finding ID: repeated examples must stay in the same split.
		path := f.Endpoint
		if u, parseErr := url.Parse(path); parseErr == nil {
			path = u.Path
		}
		h := sha256.Sum256([]byte("ffuuzz-dataset-group/v1\n" + endpoint.NormalizePath(path)))
		r.GroupSHA256 = hex.EncodeToString(h[:])
	}
	if err := s.cfg.Learning.AddReview(ctx, f.CampaignID, r, *in.ExpectedRevision); err != nil {
		if errors.Is(err, model.ErrReviewConflict) {
			return nil, Fail("REVIEW_CONFLICT", "review changed; reload the latest revision", KindConflict)
		}
		return nil, err
	}
	return &r, nil
}

func (s *LearningService) Reviews(ctx context.Context, id string, limit, offset int) ([]model.FindingReview, error) {
	if err := ValidatePage(limit, offset); err != nil {
		return nil, err
	}
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if _, err := s.findings.Finding(ctx, id); err != nil {
		return nil, err
	}
	if s.cfg.Learning == nil {
		return nil, Fail("UNAVAILABLE", "review storage is unavailable", KindUnavailable)
	}
	return s.cfg.Learning.ListReviews(ctx, id, limit, offset)
}

func (s *LearningService) Dataset(ctx context.Context, id string, limit, offset int) ([]model.DatasetExample, error) {
	if err := ValidatePage(limit, offset); err != nil {
		return nil, err
	}
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if s.cfg.Campaigns == nil || s.cfg.Learning == nil {
		return nil, Fail("UNAVAILABLE", "dataset storage is unavailable", KindUnavailable)
	}
	c, err := s.cfg.Campaigns.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, Fail("NOT_FOUND", "campaign not found", KindNotFound)
	}
	rows, err := s.cfg.Learning.ListReviewed(ctx, id, limit, offset)
	if err != nil {
		return nil, err
	}
	out := make([]model.DatasetExample, 0, len(rows))
	for _, r := range rows {
		if r.Features == nil || r.GroupSHA256 == "" || (r.Label != "true_positive" && r.Label != "false_positive") {
			continue
		}
		n, parseErr := strconv.ParseUint(r.GroupSHA256[:min(len(r.GroupSHA256), 8)], 16, 32)
		if parseErr != nil {
			return nil, Fail("INVALID_DATASET", "dataset group is invalid", KindInternal)
		}
		split := "train"
		if n%100 >= 90 {
			split = "test"
		} else if n%100 >= 80 {
			split = "validation"
		}
		out = append(out, model.DatasetExample{SchemaVersion: 1, FeatureSchemaVersion: r.Features.SchemaVersion, FindingID: r.FindingID, Label: r.Label, Priority: r.Priority, ReviewRevision: r.Revision, Split: split, GroupSHA256: r.GroupSHA256, InputSHA256: r.InputSHA256, Features: r.Features.Values, Missing: r.Features.Missing})
	}
	return out, nil
}
