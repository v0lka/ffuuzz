package operations

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"sort"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/jobruntime"
)

// ResponseClusterStore persists only a finished, immutable advisory snapshot.
type ResponseClusterStore interface {
	SaveResponseClusters(context.Context, model.ResponseClusterRun, []model.ResponseClusterItem) error
	GetResponseCluster(context.Context, string) (*model.ResponseClusterRun, error)
	ListResponseClusters(context.Context, string, int, int) ([]model.ResponseClusterRun, error)
	ResponseClusterItems(context.Context, string, int, int) ([]model.ResponseClusterItem, error)
}

const clusterArtifactBytes = 1 << 20
const clusterReadBytes = 32 << 20

// ClusterResponses reads private bodies locally without invoking replay or LLM.
func (s *LearningService) ClusterResponses(ctx context.Context, campaign string, in model.ResponseClusterInput) (*model.ResponseClusterRun, error) {
	if s.cfg.MLOfflinePaused {
		return nil, mlOfflinePausedError()
	}
	campaign, err := NormalizeID(campaign)
	if err != nil {
		return nil, err
	}
	if in.Clusters == 0 {
		in.Clusters = 3
	}
	seed := int64(42)
	if in.Seed != nil {
		seed = *in.Seed
	}
	if in.Clusters < 2 || in.Clusters > 8 || seed < 0 || seed > 2147483647 {
		return nil, Fail("INVALID_CLUSTER_CONFIG", "clusters must be 2–8 and seed must be 0–2147483647", KindUnprocessable)
	}
	if len(in.FindingIDs) > ml.MaxDocuments {
		return nil, Fail("SELECTION_TOO_LARGE", "select at most 200 findings", KindUnprocessable)
	}
	if s.cfg.Campaigns == nil || s.cfg.Findings == nil || s.cfg.ResponseClusters == nil {
		return nil, Fail("UNAVAILABLE", "response clustering storage is unavailable", KindUnavailable)
	}
	// Admission covers source selection, I/O and persistence under one deadline.
	ctx, finish, err := s.coordinator.Tasks.Begin(ctx, "clustering", 1, 20*time.Second)
	if err != nil {
		busy := Fail("CLUSTERING_BUSY", "local clustering is busy or shutting down", KindConflict)
		return nil, jobruntime.TaskError(err, busy, busy)
	}
	defer finish()
	c, err := s.cfg.Campaigns.GetByID(ctx, campaign)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, Fail("NOT_FOUND", "campaign not found", KindNotFound)
	}
	ids := append([]string(nil), in.FindingIDs...)
	for i, id := range ids {
		parsed, e := uuid.Parse(id)
		if e != nil {
			return nil, Fail("INVALID_ID", "a valid UUID is required", KindInvalid)
		}
		ids[i] = parsed.String()
	}
	sort.Strings(ids)
	for i := 1; i < len(ids); i++ {
		if ids[i] == ids[i-1] {
			return nil, Fail("INVALID_SELECTION", "finding IDs must be distinct", KindUnprocessable)
		}
	}
	// An implicit selection is all-or-error, never a silently truncated cohort.
	if len(ids) == 0 {
		rows, e := s.cfg.Findings.ListAll(ctx, campaign, "", "", nil, ml.MaxDocuments+1, 0)
		if e != nil {
			return nil, e
		}
		if len(rows) > ml.MaxDocuments {
			return nil, Fail("SELECTION_TOO_LARGE", "select at most 200 explicit finding IDs", KindUnprocessable)
		}
		for _, f := range rows {
			ids = append(ids, f.ID)
		}
		sort.Strings(ids)
	}
	r := model.ResponseClusterRun{ID: uuid.NewString(), CampaignID: c.ID, SchemaVersion: 1, AlgorithmVersion: ml.AlgorithmVersion, TokenizerVersion: ml.TokenizerVersion, SourceKind: "finding_artifact_matched_responses", Seed: seed, RequestedClusters: in.Clusters, Status: "insufficient_data", CreatedAt: time.Now().UTC(), Selected: len(ids), Limitations: []string{"findings_only_cohort", "rarity_is_not_vulnerability", "raw_terms_not_retained", "real_labeled_quality_unverified"}, Clusters: []model.ResponseCluster{}, Limits: model.ResponseClusterLimits{MaxFindings: ml.MaxDocuments, MaxBodyBytes: ml.MaxBodyBytes, MaxArtifactBytes: clusterArtifactBytes, MaxReadBytes: clusterReadBytes, MaxTerms: ml.MaxTerms, MaxTokens: ml.MaxTokens, MaxIterations: ml.MaxIterations, TimeoutSeconds: 20}}
	items := make([]model.ResponseClusterItem, 0, len(ids))
	docs := []ml.Document{}
	positions := []int{}
	readBytes := int64(0)
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		f, e := s.cfg.Findings.GetByID(ctx, id)
		if e != nil {
			return nil, e
		}
		if f == nil || f.CampaignID != c.ID {
			return nil, Fail("INVALID_SELECTION", "every finding must belong to the campaign", KindUnprocessable)
		}
		item, body, e := s.clusterObservation(ctx, f, &readBytes)
		if e != nil {
			return nil, e
		}
		if item.State == "ready" {
			positions = append(positions, len(items))
			docs = append(docs, ml.Document{Body: body})
		}
		items = append(items, item)
	}
	// Hash source receipts and effective options before assigning any clusters.
	manifest, _ := json.Marshal(struct {
		SchemaVersion                int
		Algorithm, Tokenizer, Source string
		Limits                       model.ResponseClusterLimits
		Seed                         int64
		K                            int
		Items                        []model.ResponseClusterItem
	}{r.SchemaVersion, r.AlgorithmVersion, r.TokenizerVersion, r.SourceKind, r.Limits, seed, in.Clusters, items})
	h := sha256.Sum256(manifest)
	r.InputSHA256 = hex.EncodeToString(h[:])
	result, err := ml.Cluster(ctx, docs, in.Clusters, seed)
	if err != nil {
		return nil, err
	}
	r.Iterations = result.Iterations
	r.VocabularySize = result.VocabularySize
	r.VocabularyLimited = result.VocabularyLimited
	r.EffectiveClusters = len(result.Sizes)
	for j, p := range positions {
		if result.Assignments[j] < 0 {
			items[p].State = "insufficient_data"
			items[p].ReasonCode = result.Reasons[j]
			if items[p].ReasonCode == "TOKEN_LIMIT" {
				items[p].State = "truncated"
			}
			continue
		}
		id, d := result.Assignments[j], result.Distances[j]
		items[p].State = "clustered"
		items[p].ClusterID = &id
		items[p].Distance = &d
		r.Clustered++
	}
	if r.Clustered > 0 {
		r.Status = "completed"
	}
	r.Excluded = r.Selected - r.Clustered
	for id, size := range result.Sizes {
		r.Clusters = append(r.Clusters, model.ResponseCluster{ClusterID: id, Size: size, Share: float64(size) / float64(r.Clustered)})
	}
	if r.Excluded > 0 {
		r.Limitations = append(r.Limitations, "excluded_observations")
	}
	if result.VocabularyLimited {
		r.Limitations = append(r.Limitations, "vocabulary_limit")
	}
	if result.Iterations == ml.MaxIterations {
		r.Limitations = append(r.Limitations, "iteration_limit")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.cfg.ResponseClusters.SaveResponseClusters(ctx, r, items); err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *LearningService) ResponseCluster(ctx context.Context, id string) (*model.ResponseClusterRun, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if s.cfg.ResponseClusters == nil {
		return nil, Fail("UNAVAILABLE", "response clustering storage is unavailable", KindUnavailable)
	}
	r, err := s.cfg.ResponseClusters.GetResponseCluster(ctx, id)
	if err != nil {
		return nil, err
	}
	if r == nil {
		return nil, Fail("NOT_FOUND", "response clustering run not found", KindNotFound)
	}
	return r, nil
}
func (s *LearningService) ResponseClusterRuns(ctx context.Context, campaign string, limit, offset int) ([]model.ResponseClusterRun, error) {
	campaign, err := NormalizeID(campaign)
	if err != nil {
		return nil, err
	}
	if err := ValidatePage(limit, offset); err != nil {
		return nil, err
	}
	if s.cfg.ResponseClusters == nil || s.cfg.Campaigns == nil {
		return nil, Fail("UNAVAILABLE", "response clustering storage is unavailable", KindUnavailable)
	}
	c, err := s.cfg.Campaigns.GetByID(ctx, campaign)
	if err != nil {
		return nil, err
	}
	if c == nil {
		return nil, Fail("NOT_FOUND", "campaign not found", KindNotFound)
	}
	return s.cfg.ResponseClusters.ListResponseClusters(ctx, campaign, limit, offset)
}
func (s *LearningService) ResponseClusterItems(ctx context.Context, id string, limit, offset int) ([]model.ResponseClusterItem, error) {
	if err := ValidatePage(limit, offset); err != nil {
		return nil, err
	}
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if _, err := s.ResponseCluster(ctx, id); err != nil {
		return nil, err
	}
	return s.cfg.ResponseClusters.ResponseClusterItems(ctx, id, limit, offset)
}
