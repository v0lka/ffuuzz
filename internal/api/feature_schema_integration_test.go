package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/db"
	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"ffuuzz/internal/triage"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// A human revision observes new context without rewriting a historical V1 review.
func TestLiveFeatureSchemaMixedReviewsAndFrozenModels(t *testing.T) {
	d := triageAcceptanceDB(t)
	ctx := context.Background()
	cid, root := uuid.NewString(), t.TempDir()
	if _, err := d.DB.Exec(`INSERT INTO campaigns(id,name)VALUES($1,'Mixed immutable feature schemas')`, cid); err != nil {
		t.Fatal(err)
	}
	learning, models := db.NewLearningStore(d.DB), db.NewMLTriageStore(d.DB)
	ops := operations.NewEphemeral(operations.Config{Campaigns: db.NewCampaignStore(d.DB, zerolog.Nop()), Findings: db.NewFindingStore(d.DB, zerolog.Nop()), Artifacts: db.NewArtifactStore(d.DB, zerolog.Nop()), Learning: learning, MLTriage: models, ArtifactDir: root})
	s := newTestServer(t, func(c *testServerConfig) { c.Operations = ops })
	t.Cleanup(func() { _ = s.Shutdown(ctx); _ = ops.Close(ctx) })
	ids := []string{}
	for _, route := range []string{"/private-route-a/1", "/private-route-b/2"} {
		id := uuid.NewString()
		ids = append(ids, id)
		if _, err := d.DB.Exec(`INSERT INTO findings(id,campaign_id,type,status,severity,signature,method,endpoint,details)VALUES($1::uuid,$2,'SERVER_ERROR','UNCONFIRMED','INFO',($1::uuid)::text,'POST',$3,'{}')`, id, cid, route); err != nil {
			t.Fatal(err)
		}
		// Three complete trials retain full wire sizes despite captured prefixes.
		proof := &model.ServerErrorEvidence{Verdict: "confirmed", HTTPStatus: 500, Runs: 3, CompletedRuns: 3, MatchedRuns: 3, HealthyControlPairs: 3}
		for run := 1; run <= 3; run++ {
			for _, role := range []string{"control_before", "candidate", "control_after"} {
				status, outcome, multiplier := 200, "response", 1
				if role == "candidate" {
					status, outcome, multiplier = 500, "server_error", 2
				}
				proof.Samples = append(proof.Samples, model.ServerErrorSample{Run: run, Role: role, Outcome: outcome, HTTPStatus: status, ObservedMs: int64(run * multiplier * 10), Response: &model.ResponseCapture{ObservedBytes: run * multiplier * 100, CapturedBytes: 1, Truncated: true, Complete: true}})
			}
		}
		payload := model.ArtifactPayload{FindingID: id, CampaignID: cid, MutationOps: []string{"json:PRIVATE_VALUE"}, FailureCriterion: model.FailureCriterion{ServerErrorEvidence: proof}, Session: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "POST", Path: route}, Response: model.ResponseData{Status: 500}}}}}
		data, err := json.Marshal(payload)
		if err != nil {
			t.Fatal(err)
		}
		name := id + ".json"
		if err = os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err = d.DB.Exec(`INSERT INTO artifacts(finding_id,file_path,state,size_bytes,sha256)VALUES($1,$2,'READY',$3,$4)`, id, name, len(data), artifactio.Digest(data)); err != nil {
			t.Fatal(err)
		}
	}
	// Restore one authentic V1-shaped review as a pre-upgrade stored snapshot.
	e, err := ops.FindingEvidence(ctx, ids[0])
	if err != nil {
		t.Fatal(err)
	}
	v1 := triage.ExtractFeatures(e)
	group := sha256.Sum256([]byte("ffuuzz-dataset-group/v1\n" + endpoint.NormalizePath("/private-route-a/1")))
	legacy := model.FindingReview{ID: uuid.NewString(), FindingID: ids[0], Revision: 1, Label: "true_positive", Reviewer: "synthetic", CreatedAt: time.Now().UTC(), Features: v1, InputSHA256: v1.InputSHA256, GroupSHA256: hex.EncodeToString(group[:])}
	if err = learning.AddReview(ctx, cid, legacy, 0); err != nil {
		t.Fatal(err)
	}
	w := triageAPIRequest(t, s, "POST", "findings/"+ids[1]+"/reviews", map[string]any{"label": "true_positive", "reviewer": "synthetic", "expected_revision": 0})
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	train := func() model.MLTriageModelRecord {
		t.Helper()
		w := triageAPIRequest(t, s, "POST", "campaigns/"+cid+"/ml-triage/models", map[string]any{})
		var m model.MLTriageModelRecord
		if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &m) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		return m
	}
	before := train()
	coverage := func(m model.MLTriageModelRecord, old, current int) {
		t.Helper()
		c := m.Summary.FeatureCoverage
		if m.Summary.FeatureSchemaVersion != 2 || c == nil {
			t.Fatal(m)
		}
		legacy, native, measured := 0, 0, 0
		for _, split := range []model.MLTriageSplitFeatureCoverage{c.Train, c.Validation, c.Test} {
			legacy += split.LegacyExamples
			native += split.CurrentExamples
			for _, name := range []string{"endpoint_pattern", "mutation_type", "baseline_latency_correlation", "baseline_body_correlation", "baseline_latency_pairs", "baseline_body_pairs", "reproducibility_rate", "reproduction_completed_runs", "reproduction_matched_runs"} {
				if split.Present[name] != split.CurrentExamples {
					t.Fatal("native observations missing or legacy snapshots backfilled", split)
				}
			}
			measured += split.Present["reproducibility_rate"]
		}
		if legacy != old || native != current || measured != current {
			t.Fatal(c)
		}
	}
	coverage(before, 1, 1)
	stored, err := models.GetTriageModel(ctx, before.ID)
	if err != nil {
		t.Fatal(err)
	}
	frozen, _ := json.Marshal(stored)
	// Reading current features or exporting data leaves the old revision untouched.
	w = triageAPIRequest(t, s, "GET", "findings/"+ids[0]+"/features", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"schema_version":2`) || strings.Contains(w.Body.String(), "PRIVATE_") {
		t.Fatal(w.Code, w.Body.String())
	}
	examples, err := ops.Dataset(ctx, cid, 50, 0)
	if err != nil || len(examples) != 2 {
		t.Fatal(examples, err)
	}
	for _, x := range examples {
		if x.FindingID == ids[0] && x.FeatureSchemaVersion != 1 {
			t.Fatal("export silently upgraded history", x)
		}
	}
	w = triageAPIRequest(t, s, "POST", "findings/"+ids[0]+"/reviews", map[string]any{"label": "true_positive", "reviewer": "synthetic", "expected_revision": 1})
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	after := train()
	coverage(after, 0, 2)
	if after.ID == before.ID || after.Summary.DatasetSHA256 == before.Summary.DatasetSHA256 {
		t.Fatal("new human revision did not create a new fit")
	}
	history, err := learning.ListReviews(ctx, ids[0], 50, 0)
	if err != nil || len(history) != 2 || history[0].Features.SchemaVersion != 2 || history[1].Features.SchemaVersion != 1 {
		t.Fatal("immutable source changed", history, err)
	}
	oldFeatures, _ := json.Marshal(history[1].Features)
	originalFeatures, _ := json.Marshal(v1)
	if string(oldFeatures) != string(originalFeatures) {
		t.Fatal("old review observations changed")
	}
	stored, err = models.GetTriageModel(ctx, before.ID)
	if err != nil {
		t.Fatal(err)
	}
	unchanged, _ := json.Marshal(stored)
	if string(frozen) != string(unchanged) {
		t.Fatal("retraining changed a stored model or provenance")
	}
}
