package db

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLiveLearningHistoryReviewsQuotaAndPartitioning(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	s := NewLearningStore(d.DB)
	cid, fid := uuid.NewString(), uuid.NewString()
	if _, err := d.DB.Exec(`INSERT INTO campaigns(id,name) VALUES($1,'learning acceptance')`, cid); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`INSERT INTO findings(id,campaign_id,type,signature,method,endpoint,details) VALUES($1,$2,'SERVER_ERROR','learning','POST','/users/123','{}')`, fid, cid); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.DB.Exec(`UPDATE storage_budget SET max_bytes=1073741824,max_rows=1000000 WHERE id`)
		_ = d.SetFindingsPartitioning(ctx, false)
		_, _ = d.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, cid)
		_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, cid)
	})
	feature := &model.FindingFeatures{SchemaVersion: 1, InputSHA256: strings.Repeat("a", 64), Values: map[string]any{"candidate_status": 500}, Missing: []string{"control_body_bytes"}}
	r := model.FindingReview{ID: uuid.NewString(), FindingID: fid, Revision: 1, Label: "true_positive", Reviewer: "analyst", Reason: "retained", CreatedAt: time.Now().UTC(), InputSHA256: feature.InputSHA256, GroupSHA256: strings.Repeat("b", 64), Features: feature}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); copy := r; copy.ID = uuid.NewString(); errs <- s.AddReview(ctx, cid, copy, 0) }()
	}
	wg.Wait()
	close(errs)
	accepted, conflicts := 0, 0
	for err := range errs {
		if err == nil {
			accepted++
		} else if errors.Is(err, model.ErrReviewConflict) {
			conflicts++
		} else {
			t.Fatal(err)
		}
	}
	if accepted != 1 || conflicts != 1 {
		t.Fatal(accepted, conflicts)
	}
	rows, err := s.ListReviewed(ctx, cid, 50, 0)
	if err != nil || len(rows) != 1 || rows[0].Features.InputSHA256 != feature.InputSHA256 {
		t.Fatal(rows, err)
	}
	r.ID, r.Revision, r.Label, r.Features = uuid.NewString(), 2, "unknown", nil
	if err := s.AddReview(ctx, cid, r, 1); err != nil {
		t.Fatal(err)
	}
	rows, err = s.ListReviewed(ctx, cid, 50, 0)
	if err != nil || len(rows) != 0 {
		t.Fatal("unknown did not supersede label", rows, err)
	}
	rows, err = s.ListReviews(ctx, fid, 50, 0)
	if err != nil || len(rows) != 2 || rows[0].Revision != 2 || rows[1].Features == nil {
		t.Fatal("revision history lost", rows, err)
	}
	makeRun := func(name string) model.AnalysisRun {
		input := json.RawMessage(`{"schema_version":2,"state":"ready"}`)
		h := sha256.Sum256(input)
		return model.AnalysisRun{ID: uuid.NewString(), FindingID: fid, Status: "running", StartedAt: time.Now().UTC(), EvidenceSchemaVersion: 2, InputSHA256: hex.EncodeToString(h[:]), PromptVersion: "fixture-v1", ModelRequested: name, Input: input}
	}
	finish := func(r model.AnalysisRun, status string) model.AnalysisRun {
		now := time.Now().UTC()
		r.Status = status
		r.CompletedAt = &now
		r.ModelUsed = r.ModelRequested
		if status == "succeeded" {
			r.Analysis = &model.LLMAnalysis{Classification: "fixture", ModelUsed: r.ModelUsed, Severity: model.SeverityLow}
		} else {
			r.ErrorCode = "LLM_EMPTY"
		}
		r.Input = nil
		return r
	}
	old, newer := makeRun("ollama/old"), makeRun("ollama/new")
	for _, run := range []model.AnalysisRun{old, newer} {
		if err := s.BeginAnalysis(ctx, cid, run); err != nil {
			t.Fatal(err)
		}
	}
	for _, run := range []model.AnalysisRun{newer, old} {
		if err := s.FinishAnalysis(ctx, finish(run, "succeeded")); err != nil {
			t.Fatal(err)
		}
	}
	var latest string
	if err := d.DB.Get(&latest, `SELECT llm_analysis->>'model_used' FROM findings WHERE id=$1`, fid); err != nil || latest != "ollama/new" {
		t.Fatal("older completion replaced newer result", latest, err)
	}
	failed := makeRun("ollama/fail")
	if err := s.BeginAnalysis(ctx, cid, failed); err != nil {
		t.Fatal(err)
	}
	if err := s.FinishAnalysis(ctx, finish(failed, "failed")); err != nil {
		t.Fatal(err)
	}
	interrupted := makeRun("ollama/interrupted")
	if err := s.BeginAnalysis(ctx, cid, interrupted); err != nil {
		t.Fatal(err)
	}
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	history, err := s.ListAnalyses(ctx, fid, 2, 0)
	if err != nil || len(history) != 2 || history[0].Status != "interrupted" || history[1].Status != "failed" || history[0].ErrorCode != "RESTARTED" || len(history[0].Input) > 0 {
		t.Fatal(history, err)
	}
	var retainedInput bool
	if err := d.DB.Get(&retainedInput, `SELECT input_json<>'' AND NOT(data ? '_reserve') FROM finding_analysis_runs WHERE id=$1`, old.ID); err != nil || !retainedInput {
		t.Fatal("safe input not retained", err)
	}
	saved, err := s.GetAnalysis(ctx, fid, old.ID)
	if err != nil || saved == nil {
		t.Fatal(saved, err)
	}
	digest := sha256.Sum256(saved.Input)
	if hex.EncodeToString(digest[:]) != saved.InputSHA256 {
		t.Fatal("stored input no longer matches its digest")
	}
	if unrelated, err := s.GetAnalysis(ctx, uuid.NewString(), old.ID); err != nil || unrelated != nil {
		t.Fatal("cross-finding input access", unrelated, err)
	}
	reserved := makeRun("ollama/reserved")
	if err := s.BeginAnalysis(ctx, cid, reserved); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=used_bytes WHERE id`); err != nil {
		t.Fatal(err)
	}
	if err := s.BeginAnalysis(ctx, cid, makeRun("ollama/rejected")); operations.PublicError(err).Code != "STORAGE_LIMIT" {
		t.Fatal("quota did not stop new analysis", err)
	}
	largeResult := finish(reserved, "succeeded")
	largeResult.Analysis.Description = strings.Repeat("x", 120<<10)
	if err := s.FinishAnalysis(ctx, largeResult); err != nil {
		t.Fatal("reserved completion failed at capacity", err)
	}
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=1073741824 WHERE id`); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{true, false} {
		if err := d.SetFindingsPartitioning(ctx, enabled); err != nil {
			t.Fatal("new metadata prevented layout change", enabled, err)
		}
		h, err := s.ListAnalyses(ctx, fid, 50, 0)
		if err != nil || len(h) != 5 {
			t.Fatal("layout lost history", len(h), err)
		}
	}
}
