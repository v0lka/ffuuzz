package operations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/jobruntime"
)

const maxTriageExamples = 1000
const maxTriageFindings = 200

// The consuming service owns persistence; transports cannot supply fitted models.
type MLTriageStore interface {
	TriageTrainingSnapshot(context.Context, []string, int) ([]model.FindingReview, error)
	SaveTriageModel(context.Context, model.MLTriageStoredModel) (*model.MLTriageModelRecord, error)
	GetTriageModel(context.Context, string) (*model.MLTriageStoredModel, error)
	ListTriageModels(context.Context, string, int, int) ([]model.MLTriageModelRecord, error)
	SaveTriageRun(context.Context, model.MLTriageRun, []model.MLTriageRunItem) (*model.MLTriageRun, error)
	GetTriageRun(context.Context, string) (*model.MLTriageRun, error)
	ListTriageRuns(context.Context, string, int, int) ([]model.MLTriageRun, error)
	TriageRunItems(context.Context, string, int, int) ([]model.MLTriageRunItem, error)
}

// Explicit training reads one consistent latest-review snapshot, including feedback.
func (s *LearningService) TrainMLTriage(ctx context.Context, campaign string, in model.MLTriageTrainingInput) (*model.MLTriageModelRecord, error) {
	if s.cfg.MLOfflinePaused {
		return nil, mlOfflinePausedError()
	}
	c, err := s.campaigns.Campaign(ctx, campaign)
	if err != nil {
		return nil, err
	}
	campaign = c.ID
	if s.cfg.MLTriage == nil {
		return nil, Fail("UNAVAILABLE", "ML triage storage is unavailable", KindUnavailable)
	}
	ids := append([]string(nil), in.TrainingCampaignIDs...)
	if len(ids) == 0 {
		ids = []string{campaign}
	}
	ids, err = triageSelection(ids, 16)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		if _, err = s.campaigns.Campaign(ctx, id); err != nil {
			return nil, err
		}
	}
	cfg := ml.DefaultTriageTrainConfig()
	if in.Config != nil {
		cfg = *in.Config
	}
	// Reject invalid budgets before reading or preparing any review snapshots.
	cfg, err = ml.ResolveTriageTrainConfig(cfg)
	if err != nil {
		return nil, triageAlgorithmError(err)
	}
	ctx, finish, err := s.triageTask(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	reviews, err := s.cfg.MLTriage.TriageTrainingSnapshot(ctx, ids, maxTriageExamples+1)
	if err != nil {
		return nil, err
	}
	if len(reviews) > maxTriageExamples {
		return nil, Fail("DATASET_TOO_LARGE", "select sources containing at most 1000 labeled findings", KindUnprocessable)
	}
	samples := make([]model.MLTriageSample, 0, len(reviews))
	for _, r := range reviews {
		if r.Features == nil || len(r.GroupSHA256) != 64 {
			return nil, Fail("INVALID_DATASET", "review snapshot is missing versioned features or grouping provenance", KindUnprocessable)
		}
		n, e := strconv.ParseUint(r.GroupSHA256[:8], 16, 32)
		if e != nil {
			return nil, Fail("INVALID_DATASET", "review grouping provenance is invalid", KindUnprocessable)
		}
		split := "train"
		if n%100 >= 90 {
			split = "test"
		} else if n%100 >= 80 {
			split = "validation"
		}
		x := model.DatasetExample{SchemaVersion: 1, FeatureSchemaVersion: r.Features.SchemaVersion, FindingID: r.FindingID, Label: r.Label, Priority: r.Priority, ReviewRevision: r.Revision, Split: split, GroupSHA256: r.GroupSHA256, InputSHA256: r.InputSHA256, Features: r.Features.Values, Missing: r.Features.Missing}
		samples = append(samples, model.MLTriageSample{Example: x, ReviewID: r.ID, Source: "human_review"})
	}
	snapshot, err := json.Marshal(samples)
	if err != nil {
		return nil, Fail("INVALID_DATASET", "review features cannot be encoded", KindUnprocessable)
	}
	if len(snapshot) > 2<<20 {
		return nil, Fail("DATASET_TOO_LARGE", "training snapshot exceeds 2 MiB", KindUnprocessable)
	}
	fit, err := ml.TrainTriage(ctx, samples, cfg)
	if err != nil {
		return nil, triageAlgorithmError(err)
	}
	data, err := ml.MarshalTriageModel(fit)
	if err != nil {
		return nil, triageAlgorithmError(err)
	}
	r := model.MLTriageModelRecord{ID: uuid.NewString(), CampaignID: campaign, CreatedAt: time.Now().UTC(), ModelDigest: fit.Summary.ModelDigest, TrainingCampaignIDs: ids, Summary: ml.TriageSummary(fit)}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return s.cfg.MLTriage.SaveTriageModel(ctx, model.MLTriageStoredModel{Record: r, ModelJSON: data, SamplesJSON: snapshot})
}

// One resource slot bounds training, inference and embedding work together.
func (s *LearningService) triageTask(ctx context.Context) (context.Context, func(), error) {
	child, finish, err := s.coordinator.Tasks.Begin(ctx, "ml_triage", 1, 30*time.Second)
	if err != nil {
		busy := Fail("ML_TRIAGE_BUSY", "ML triage is busy or shutting down", KindConflict)
		return nil, nil, jobruntime.TaskError(err, busy, busy)
	}
	return child, finish, nil
}

func triageSelection(ids []string, maximum int) ([]string, error) {
	if len(ids) > maximum {
		return nil, Fail("SELECTION_TOO_LARGE", "ML selection exceeds its limit", KindUnprocessable)
	}
	for i, id := range ids {
		parsed, err := uuid.Parse(id)
		if err != nil {
			return nil, Fail("INVALID_ID", "a valid UUID is required", KindInvalid)
		}
		ids[i] = parsed.String()
	}
	sort.Strings(ids)
	for i := 1; i < len(ids); i++ {
		if ids[i] == ids[i-1] {
			return nil, Fail("INVALID_SELECTION", "IDs must be distinct", KindUnprocessable)
		}
	}
	return ids, nil
}

// Algorithm failures expose fixed codes; no model internals enter public errors.
func triageAlgorithmError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	for _, candidate := range []struct {
		err           error
		code, message string
	}{
		{ml.ErrTriageLeakage, "DATASET_LEAKAGE", "training sources overlap held-out groups or inputs"},
		{ml.ErrTriageConflict, "REVIEW_CONFLICT", "duplicate input reviews disagree"},
		{ml.ErrTriageDataset, "INVALID_DATASET", "training reviews have invalid provenance or labels"},
		{ml.ErrTriageFeatures, "INVALID_FEATURES", "finding features do not match the supported schema"},
		{ml.ErrTriageModel, "INVALID_MODEL", "stored ML model is invalid"},
		{ml.ErrTriageLimits, "ML_RESOURCE_LIMIT", "ML resource limits exceeded"},
	} {
		if errors.Is(err, candidate.err) {
			return Fail(candidate.code, candidate.message, KindUnprocessable)
		}
	}
	return Fail("INVALID_ML_INPUT", "ML input, dataset or model is invalid", KindUnprocessable)
}

func (s *LearningService) MLTriageModel(ctx context.Context, id string) (*model.MLTriageModelRecord, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if s.cfg.MLTriage == nil {
		return nil, Fail("UNAVAILABLE", "ML triage storage is unavailable", KindUnavailable)
	}
	r, err := s.cfg.MLTriage.GetTriageModel(ctx, id)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, Fail("NOT_FOUND", "ML triage model not found", KindNotFound)
	}
	return &r.Record, nil
}
func (s *LearningService) MLTriageModels(ctx context.Context, campaign string, limit, offset int) ([]model.MLTriageModelRecord, error) {
	if err := ValidatePage(limit, offset); err != nil {
		return nil, err
	}
	campaign, err := NormalizeID(campaign)
	if err != nil {
		return nil, err
	}
	if _, err := s.campaigns.Campaign(ctx, campaign); err != nil {
		return nil, err
	}
	if s.cfg.MLTriage == nil {
		return nil, Fail("UNAVAILABLE", "ML triage storage is unavailable", KindUnavailable)
	}
	return s.cfg.MLTriage.ListTriageModels(ctx, campaign, limit, offset)
}
func (s *LearningService) MLTriageRun(ctx context.Context, id string) (*model.MLTriageRun, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if s.cfg.MLTriage == nil {
		return nil, Fail("UNAVAILABLE", "ML triage storage is unavailable", KindUnavailable)
	}
	r, err := s.cfg.MLTriage.GetTriageRun(ctx, id)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, Fail("NOT_FOUND", "ML triage run not found", KindNotFound)
	}
	return r, nil
}
func (s *LearningService) MLTriageRuns(ctx context.Context, campaign string, limit, offset int) ([]model.MLTriageRun, error) {
	if err := ValidatePage(limit, offset); err != nil {
		return nil, err
	}
	campaign, err := NormalizeID(campaign)
	if err != nil {
		return nil, err
	}
	if _, err := s.campaigns.Campaign(ctx, campaign); err != nil {
		return nil, err
	}
	if s.cfg.MLTriage == nil {
		return nil, Fail("UNAVAILABLE", "ML triage storage is unavailable", KindUnavailable)
	}
	return s.cfg.MLTriage.ListTriageRuns(ctx, campaign, limit, offset)
}
func (s *LearningService) MLTriageRunItems(ctx context.Context, id string, limit, offset int) ([]model.MLTriageRunItem, error) {
	if err := ValidatePage(limit, offset); err != nil {
		return nil, err
	}
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if _, err := s.MLTriageRun(ctx, id); err != nil {
		return nil, err
	}
	return s.cfg.MLTriage.TriageRunItems(ctx, id, limit, offset)
}

func triageDigest(value any) string {
	b, _ := json.Marshal(value)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}
