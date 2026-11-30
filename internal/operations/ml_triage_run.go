package operations

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"sort"
	"time"

	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
	"github.com/google/uuid"
)

// Applying a model creates immutable advice; it never writes formal finding state.
func (s *LearningService) RunMLTriage(ctx context.Context, campaign string, in model.MLTriageRunInput) (*model.MLTriageRun, error) {
	if s.cfg.MLOfflinePaused {
		return nil, mlOfflinePausedError()
	}
	c, err := s.campaigns.Campaign(ctx, campaign)
	if err != nil {
		return nil, err
	}
	campaign = c.ID
	if s.cfg.MLTriage == nil || s.cfg.Findings == nil {
		return nil, Fail("UNAVAILABLE", "ML triage storage is unavailable", KindUnavailable)
	}
	in.ModelID, err = NormalizeID(in.ModelID)
	if err != nil {
		return nil, err
	}
	ids, err := triageSelection(append([]string(nil), in.FindingIDs...), maxTriageFindings)
	if err != nil {
		return nil, err
	}
	if cfg := in.Cluster; cfg != nil && (math.IsNaN(cfg.Epsilon) || math.IsInf(cfg.Epsilon, 0) || cfg.Epsilon <= 0 || cfg.Epsilon > 1 || cfg.MinSamples < 2 || cfg.MinSamples > maxTriageFindings) {
		return nil, Fail("INVALID_CLUSTER_CONFIG", "epsilon must be (0,1] and min_samples 2–200", KindUnprocessable)
	}
	ctx, finish, err := s.triageTask(ctx)
	if err != nil {
		return nil, err
	}
	defer finish()
	stored, err := s.cfg.MLTriage.GetTriageModel(ctx, in.ModelID)
	if err != nil {
		return nil, err
	}
	if stored == nil || stored.Record.CampaignID != campaign {
		return nil, Fail("INVALID_MODEL_SELECTION", "model must belong to the campaign", KindUnprocessable)
	}
	fit, err := ml.UnmarshalTriageModel(stored.ModelJSON)
	if err != nil {
		return nil, Fail("INVALID_MODEL", "stored ML model failed validation", KindUnprocessable)
	}
	if fit.Summary.ModelDigest != stored.Record.ModelDigest || !reflect.DeepEqual(ml.TriageSummary(fit), stored.Record.Summary) {
		return nil, Fail("INVALID_MODEL", "stored ML model receipt does not match", KindUnprocessable)
	}
	var samples []model.MLTriageSample
	if len(stored.SamplesJSON) > 2<<20 || json.Unmarshal(stored.SamplesJSON, &samples) != nil || len(samples) > maxTriageExamples {
		return nil, Fail("INVALID_MODEL", "stored training provenance is invalid", KindUnprocessable)
	}
	// Bind membership to the fitted snapshot; held-out samples are never in-sample.
	datasetDigest, err := ml.TriageDatasetDigest(ctx, samples)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil || datasetDigest != fit.Summary.DatasetSHA256 {
		return nil, Fail("INVALID_MODEL", "stored training provenance does not match", KindUnprocessable)
	}
	members := map[string]bool{}
	for _, sample := range samples {
		if sample.Example.Split == "train" {
			members[sample.Example.FindingID] = true
		}
	}
	if len(ids) == 0 {
		rows, e := s.cfg.Findings.ListAll(ctx, campaign, "", "", nil, maxTriageFindings+1, 0)
		if e != nil {
			return nil, e
		}
		if len(rows) > maxTriageFindings {
			return nil, Fail("SELECTION_TOO_LARGE", "select at most 200 explicit finding IDs", KindUnprocessable)
		}
		for _, f := range rows {
			ids = append(ids, f.ID)
		}
		sort.Strings(ids)
	}
	r := model.MLTriageRun{ID: uuid.NewString(), CampaignID: campaign, ModelID: stored.Record.ID, ModelDigest: stored.Record.ModelDigest, CreatedAt: time.Now().UTC(), Advisory: true, Selected: len(ids), Status: "insufficient_data", ClusteringState: "disabled", ClusterConfig: in.Cluster, Limitations: []string{"advisory_only", "real_labeled_quality_unverified", "not_exploitability", "formal_findings_unchanged", "training_members_are_in_sample", "embedding_similarity_is_not_root_cause", "embeddings_use_redacted_structured_evidence"}}
	items := make([]model.MLTriageRunItem, 0, len(ids))
	texts := []string{}
	positions := []int{}
	readBytes := int64(0)
	for _, id := range ids {
		if err = ctx.Err(); err != nil {
			return nil, err
		}
		f, e := s.cfg.Findings.GetByID(ctx, id)
		if e != nil {
			return nil, e
		}
		if f == nil || f.CampaignID != campaign {
			return nil, Fail("INVALID_SELECTION", "all findings must belong to the campaign", KindUnprocessable)
		}
		item := model.MLTriageRunItem{FindingID: id, State: "unavailable", TrainingMember: members[id], ClusterState: "disabled"}
		evidence, code, e := s.triageRunEvidence(ctx, f, &readBytes)
		if e != nil {
			return nil, e
		}
		if code != "" {
			item.ReasonCode = code
			item.ClusterReason = code
			if in.Cluster != nil {
				item.ClusterState = "excluded"
			}
			items = append(items, item)
			continue
		}
		// Old fitted encoders retain their exact V1 observations and digest behavior.
		features := triage.ExtractFeatures(evidence)
		if fit.Summary.FeatureSchemaVersion == 2 {
			features = triage.ExtractFeaturesV2(evidence)
		}
		item.InputSHA256 = features.InputSHA256
		prediction, e := ml.PredictTriage(ctx, fit, features)
		if e != nil {
			return nil, triageAlgorithmError(e)
		}
		item.Prediction = &prediction
		item.State = "insufficient_data"
		if prediction.Classifier.FalsePositiveScore != nil || prediction.Ranker.PriorityScore != nil {
			item.State = "scored"
			r.Scored++
		}
		if in.Cluster != nil {
			text := triageEmbeddingText(evidence, features)
			if len(text) > ml.MaxEmbeddingBody {
				item.ClusterState = "excluded"
				item.ClusterReason = "EMBEDDING_INPUT_LIMIT"
			} else {
				item.ClusterState = "pending"
				texts = append(texts, text)
				positions = append(positions, len(items))
			}
		}
		items = append(items, item)
	}
	r.Excluded = r.Selected - r.Scored
	if r.Scored > 0 {
		r.Status = "completed"
	}
	if in.Cluster != nil {
		if err = s.clusterTriage(ctx, &r, items, texts, positions, *in.Cluster); err != nil {
			return nil, err
		}
	}
	if r.ClusteringState == "ready" {
		r.Status = "completed"
	}
	// One deterministic order covers all pages; unscored findings remain visible.
	sort.SliceStable(items, func(i, j int) bool {
		a, b := items[i].Prediction, items[j].Prediction
		if a != nil && a.Ranker.PriorityScore != nil {
			if b == nil || b.Ranker.PriorityScore == nil {
				return true
			}
			if *a.Ranker.PriorityScore != *b.Ranker.PriorityScore {
				return *a.Ranker.PriorityScore > *b.Ranker.PriorityScore
			}
		} else if b != nil && b.Ranker.PriorityScore != nil {
			return false
		}
		return items[i].FindingID < items[j].FindingID
	})
	rank := 0
	for i := range items {
		if p := items[i].Prediction; p != nil && p.Ranker.PriorityScore != nil {
			rank++
			n := rank
			items[i].Rank = &n
		}
	}
	r.InputSHA256 = triageDigest(struct {
		Model                                     string
		Cluster                                   *model.MLTriageClusterConfig
		Identity                                  *model.EmbeddingIdentity
		ClusterState, ClusterReason, ClusterInput string
		Items                                     []model.MLTriageRunItem
	}{r.ModelDigest, in.Cluster, r.ClusteringIdentity, r.ClusteringState, r.ClusteringReason, r.ClusteringInputSHA256, items})
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	return s.cfg.MLTriage.SaveTriageRun(ctx, r, items)
}

// The run has a total read budget and accepts only verified published artifacts.
func (s *LearningService) triageRunEvidence(ctx context.Context, f *model.Finding, used *int64) (*model.FindingEvidence, string, error) {
	if s.cfg.Artifacts == nil {
		return nil, "ARTIFACT_MISSING", nil
	}
	a, err := s.cfg.Artifacts.GetByFindingID(ctx, f.ID)
	if err != nil {
		return nil, "", err
	}
	if a == nil {
		return nil, "ARTIFACT_MISSING", nil
	}
	if a.FindingID != f.ID || f.ArtifactID != "" && f.ArtifactID != a.ID {
		return nil, "ARTIFACT_IDENTITY_MISMATCH", nil
	}
	if a.State != "READY" || a.SizeBytes <= 0 || len(a.SHA256) != 64 || ValidateID(a.ID) != nil {
		return nil, "ARTIFACT_UNVERIFIED", nil
	}
	if a.SizeBytes > clusterArtifactBytes {
		return nil, "ARTIFACT_SIZE_LIMIT", nil
	}
	if *used+a.SizeBytes+1 > clusterReadBytes {
		return nil, "READ_BUDGET", nil
	}
	*used += a.SizeBytes + 1
	data, err := readPublishedArtifactDataLimit(ctx, s.cfg.ArtifactDir, *a, clusterArtifactBytes)
	if err != nil {
		if ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return nil, "ARTIFACT_UNAVAILABLE", nil
	}
	p, err := parseArtifactPayload(data)
	if err != nil {
		return nil, "INVALID_ARTIFACT", nil
	}
	copyFinding := *f
	copyFinding.ArtifactID = a.ID
	e := triage.BuildFindingEvidence(&copyFinding, p)
	if e.State != "ready" {
		return nil, "INSUFFICIENT_EVIDENCE", nil
	}
	return e, "", nil
}

// Provider failures leave classification usable; request cancellation persists nothing.
func (s *LearningService) clusterTriage(ctx context.Context, r *model.MLTriageRun, items []model.MLTriageRunItem, texts []string, positions []int, cfg model.MLTriageClusterConfig) error {
	fail := func(state, code string) {
		r.ClusteringState = state
		r.ClusteringReason = code
		for _, p := range positions {
			items[p].ClusterState = state
			items[p].ClusterReason = code
		}
	}
	if !s.cfg.EmbeddingsEnabled || s.cfg.Embeddings == nil {
		fail("unavailable", "EMBEDDINGS_DISABLED")
		return nil
	}
	if len(texts) < cfg.MinSamples {
		fail("insufficient_data", "TOO_FEW_FINDINGS")
		return nil
	}
	id, err := s.cfg.Embeddings.Identity(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fail("unavailable", "EMBEDDING_PROVIDER_UNAVAILABLE")
		return nil
	}
	r.ClusteringIdentity = &id
	for _, p := range positions {
		r.ClusteringFindingIDs = append(r.ClusteringFindingIDs, items[p].FindingID)
	}
	r.ClusteringInputSHA256 = triageDigest(struct {
		Identity  model.EmbeddingIdentity
		Texts     []string
		Positions []int
	}{id, texts, positions})
	vectors := make([][]float64, 0, len(texts))
	for start := 0; start < len(texts); start += ml.MaxEmbeddingBatch {
		end := min(start+ml.MaxEmbeddingBatch, len(texts))
		batch, e := s.cfg.Embeddings.Embed(ctx, texts[start:end])
		if e != nil || len(batch) != end-start {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			code := "EMBEDDING_PROVIDER_UNAVAILABLE"
			var providerError *ml.ProviderError
			if errors.As(e, &providerError) && providerError.Code == "EMBEDDING_CONTEXT_LIMIT" {
				code = providerError.Code
			}
			fail("unavailable", code)
			return nil
		}
		for _, v := range batch {
			n, e := ml.NormalizeEmbedding(v, id.Dimension)
			if e != nil {
				fail("unavailable", "EMBEDDING_VECTOR_INVALID")
				return nil
			}
			vectors = append(vectors, n)
		}
	}
	after, err := s.cfg.Embeddings.Identity(ctx)
	if err != nil || after != id {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		fail("unavailable", "EMBEDDING_IDENTITY_CHANGED")
		return nil
	}
	result, err := ml.ClusterFindingEmbeddings(ctx, vectors, cfg.Epsilon, cfg.MinSamples)
	if err != nil {
		return triageAlgorithmError(err)
	}
	r.Clustering = &result
	r.ClusteringState = result.State
	r.ClusteringReason = result.ReasonCode
	for j, p := range positions {
		assignment, core := result.Assignments[j], result.Core[j]
		items[p].ClusterState = "clustered"
		if assignment < 0 {
			items[p].ClusterState = "noise"
		}
		items[p].ClusterID = &assignment
		items[p].ClusterCore = &core
	}
	return nil
}
