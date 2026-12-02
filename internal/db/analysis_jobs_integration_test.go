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
	"github.com/rs/zerolog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type batchTestAnalyzer struct {
	calls atomic.Int32
	run   func(context.Context, *model.FindingEvidence) (*model.LLMAnalysis, error)
}

func (a *batchTestAnalyzer) AnalyzeEvidence(ctx context.Context, e *model.FindingEvidence) (*model.LLMAnalysis, error) {
	a.calls.Add(1)
	if a.run != nil {
		return a.run(ctx, e)
	}
	return &model.LLMAnalysis{Classification: "fixture", Severity: model.SeverityLow, ModelUsed: "fixture/local"}, nil
}
func (a *batchTestAnalyzer) AnalysisIdentity() (string, string) { return "fixture/local", "fixture-v1" }

// The fixture uses the production stores and private published evidence files.
func batchFixture(t *testing.T, n int) (*Database, *AnalysisJobStore, *LearningStore, *operations.Service, string, []string, *batchTestAnalyzer) {
	t.Helper()
	return batchFixtureWithDatabase(t, n, performanceDatabase(t))
}

func batchFixtureWithDatabase(t *testing.T, n int, d *Database) (*Database, *AnalysisJobStore, *LearningStore, *operations.Service, string, []string, *batchTestAnalyzer) {
	t.Helper()
	ctx := context.Background()
	cid := uuid.NewString()
	if _, err := d.DB.Exec(`INSERT INTO campaigns(id,name) VALUES($1,'durable analysis')`, cid); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	ids := make([]string, n)
	for i := range ids {
		ids[i] = uuid.NewString()
		if _, err := d.DB.Exec(`INSERT INTO findings(id,campaign_id,type,signature,method,endpoint) VALUES($1::uuid,$2,'SERVER_ERROR',($1::uuid)::text,'POST','/fixture')`, ids[i], cid); err != nil {
			t.Fatal(err)
		}
		p := model.ArtifactPayload{FindingID: ids[i], CampaignID: cid, Session: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "POST", Query: "token=PRIVATE_QUERY", BodyB64: "UFJJVkFURV9CT0RZ"}, Response: model.ResponseData{Status: 500}}}}}
		b, _ := json.Marshal(p)
		name := ids[i] + ".json"
		if err := os.WriteFile(filepath.Join(root, name), b, 0600); err != nil {
			t.Fatal(err)
		}
		h := sha256.Sum256(b)
		if _, err := d.DB.Exec(`INSERT INTO artifacts(finding_id,file_path,state,size_bytes,sha256) VALUES($1,$2,'READY',$3,$4)`, ids[i], name, len(b), hex.EncodeToString(h[:])); err != nil {
			t.Fatal(err)
		}
	}
	jobs, history := NewAnalysisJobStore(d.DB), NewLearningStore(d.DB)
	analyzer := &batchTestAnalyzer{}
	s := operations.NewEphemeral(operations.Config{Findings: NewFindingStore(d.DB, zerolog.Nop()), Campaigns: NewCampaignStore(d.DB, zerolog.Nop()), Artifacts: NewArtifactStore(d.DB, zerolog.Nop()), ArtifactDir: root, Analyzer: analyzer, AnalysisHistory: history, BatchJobs: jobs})
	t.Cleanup(func() {
		closeCtx, c := context.WithTimeout(ctx, 5*time.Second)
		defer c()
		_ = s.Close(closeCtx)
		_, _ = d.DB.Exec(`UPDATE storage_budget SET max_bytes=1073741824,max_rows=1000000 WHERE id`)
		_, _ = d.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, cid)
		_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, cid)
	})
	return d, jobs, history, s, cid, ids, analyzer
}

func awaitBatch(t *testing.T, s *operations.Service, id string) *model.AnalysisJob {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		j, err := s.BatchJob(context.Background(), id)
		if err != nil {
			t.Fatal(err)
		}
		if j.Terminal() {
			if j.Total != j.Queued+j.Running+j.Succeeded+j.Failed+j.Skipped+j.Cancelled+j.Interrupted {
				t.Fatal("counter drift", j)
			}
			return j
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("job did not become terminal")
	return nil
}

func TestLiveDurableBatchPartialHistoryIdempotencyAndSnapshot(t *testing.T) {
	d, jobs, history, s, cid, _, a := batchFixture(t, 3)
	ctx := context.Background()
	entered, release := make(chan struct{}), make(chan struct{})
	a.run = func(ctx context.Context, e *model.FindingEvidence) (*model.LLMAnalysis, error) {
		call := a.calls.Load()
		if call == 1 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if call == 2 {
			return nil, errors.New("PRIVATE_PROVIDER_ERROR")
		}
		return &model.LLMAnalysis{Classification: "fixture", ModelUsed: "fixture/local"}, nil
	}
	j, err := s.StartAnalysisBatch(ctx, cid, "partial-key", model.AnalysisBatchInput{})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("model fixture was not reached")
	}
	dup, err := s.StartAnalysisBatch(ctx, cid, "partial-key", model.AnalysisBatchInput{})
	if err != nil || dup.ID != j.ID || a.calls.Load() != 1 {
		t.Fatal("active duplicate dispatched", dup, err)
	}
	if _, err := s.StartAnalysisBatch(ctx, cid, "partial-key", model.AnalysisBatchInput{Mode: "reanalyze"}); operations.PublicError(err).Code != "IDEMPOTENCY_CONFLICT" {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`INSERT INTO findings(id,campaign_id,type,signature,method,endpoint) VALUES($1,$2,'SERVER_ERROR','late','GET','/late')`, uuid.NewString(), cid); err != nil {
		t.Fatal(err)
	}
	close(release)
	j = awaitBatch(t, s, j.ID)
	if j.Status != "partial" || j.Total != 3 || j.Succeeded != 2 || j.Failed != 1 {
		t.Fatal(j)
	}
	items, err := jobs.BatchItems(ctx, j.ID, 50, 0)
	if err != nil || len(items) != 3 {
		t.Fatal(items, err)
	}
	for _, item := range items {
		if item.AnalysisID == "" {
			t.Fatal("analysis link missing", item)
		}
		run, err := history.GetAnalysis(ctx, item.FindingID, item.AnalysisID)
		if err != nil || run == nil || run.BatchJobID != j.ID {
			t.Fatal(run, err)
		}
		if strings.Contains(string(run.Input), "PRIVATE_") {
			t.Fatal("private evidence escaped")
		}
	}
	dup, err = s.StartAnalysisBatch(ctx, cid, "partial-key", model.AnalysisBatchInput{})
	if err != nil || dup.ID != j.ID || a.calls.Load() != 3 {
		t.Fatal("terminal duplicate dispatched", dup, err)
	}
}

func TestLiveDurableBatchCancelRetryAndDisabledReads(t *testing.T) {
	d, _, _, s, cid, _, a := batchFixture(t, 3)
	ctx := context.Background()
	entered := make(chan struct{})
	a.run = func(ctx context.Context, _ *model.FindingEvidence) (*model.LLMAnalysis, error) {
		if a.calls.Load() == 1 {
			close(entered)
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return &model.LLMAnalysis{Classification: "retried", ModelUsed: "fixture/local"}, nil
	}
	j, err := s.StartAnalysisBatch(ctx, cid, "cancel-key", model.AnalysisBatchInput{Mode: "reanalyze"})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("model fixture was not reached")
	}
	if _, err := s.CancelAnalysisBatch(ctx, j.ID); err != nil {
		t.Fatal(err)
	}
	j = awaitBatch(t, s, j.ID)
	if j.Status != "cancelled" || j.Cancelled != 3 {
		t.Fatal(j)
	}
	// Old latest successes must not make an explicit retry silently skip.
	if _, err := d.DB.Exec(`UPDATE findings SET llm_analysis='{"classification":"older success"}' WHERE campaign_id=$1`, cid); err != nil {
		t.Fatal(err)
	}
	retry, err := s.RetryAnalysisBatch(ctx, j.ID, "retry-key")
	if err != nil {
		t.Fatal(err)
	}
	retry = awaitBatch(t, s, retry.ID)
	if retry.Mode != "reanalyze" || retry.RetryOf != j.ID || retry.Succeeded != 3 || a.calls.Load() != 4 {
		t.Fatal(retry, a.calls.Load())
	}
	disabled := operations.NewEphemeral(operations.Config{BatchJobs: NewAnalysisJobStore(d.DB)})
	defer func() { _ = disabled.Close(ctx) }()
	stored, err := disabled.BatchJob(ctx, j.ID)
	if err != nil || stored.Status != "cancelled" {
		t.Fatal(stored, err)
	}
}

func TestLiveBatchRetryCanonicalizesParentAndKeepsLegacyReceipts(t *testing.T) {
	_, jobs, _, svc, cid, _, _ := batchFixture(t, 0)
	ctx := context.Background()
	parent, err := svc.StartAnalysisBatch(ctx, cid, "parent-analysis-key", model.AnalysisBatchInput{})
	if err != nil {
		t.Fatal(err)
	}
	alias := "urn:uuid:" + strings.ToUpper(parent.ID)
	first, err := svc.RetryAnalysisBatch(ctx, alias, "canonical-retry-key")
	if err != nil {
		t.Fatal(err)
	}
	replay, err := svc.RetryAnalysisBatch(ctx, parent.ID, "canonical-retry-key")
	if err != nil || replay.ID != first.ID || replay.RetryOf != parent.ID {
		t.Fatalf("canonical retry returned %+v, %v", replay, err)
	}

	// Seed a receipt written with the historical, noncanonical parent fingerprint.
	const legacyKey = "legacy-retry-key"
	legacyParent := strings.ToUpper(parent.ID)
	hash := sha256.Sum256([]byte(cid + "\n" + legacyKey))
	in := model.AnalysisBatchInput{Mode: "reanalyze"}
	now := time.Now().UTC()
	old, created, err := jobs.CreateBatch(ctx, model.AnalysisJob{
		ID: uuid.NewString(), CampaignID: cid, Status: "queued", Mode: in.Mode, RetryOf: legacyParent,
		ModelRequested: "fixture", CreatedAt: now, DeadlineAt: now.Add(time.Minute),
	}, in, hex.EncodeToString(hash[:]), in.Fingerprint(legacyParent))
	if err != nil || !created {
		t.Fatalf("legacy receipt fixture failed: %+v %v", old, err)
	}
	legacy, err := svc.RetryAnalysisBatch(ctx, parent.ID, legacyKey)
	if err != nil || legacy.ID != old.ID || legacy.RetryOf != parent.ID {
		t.Fatalf("legacy retry returned %+v, %v", legacy, err)
	}
	if observed, err := svc.BatchJob(ctx, old.ID); err != nil || observed.RetryOf != parent.ID {
		t.Fatalf("historical job exposed a noncanonical parent: %+v %v", observed, err)
	}
	if _, err := jobs.LookupAnalysisBatch(ctx, hex.EncodeToString(hash[:]), in.Fingerprint(uuid.NewString())); operations.PublicError(err).Code != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("unrelated parent bypassed fingerprint validation: %v", err)
	}
}

func TestLiveDurableBatchCrashRecoveryFencesUnknownRun(t *testing.T) {
	_, jobs, history, _, cid, ids, _ := batchFixture(t, 2)
	ctx := context.Background()
	now := time.Now().UTC()
	j, _, err := jobs.CreateBatch(ctx, model.AnalysisJob{ID: uuid.NewString(), CampaignID: cid, Status: "queued", Mode: "reanalyze", ModelRequested: "fixture", CreatedAt: now, UpdatedAt: now, DeadlineAt: now.Add(time.Minute)}, model.AnalysisBatchInput{FindingIDs: ids}, "crash-key", "args")
	if err != nil {
		t.Fatal(err)
	}
	item, err := jobs.ClaimBatchItem(ctx, j.ID)
	if err != nil || item == nil {
		t.Fatal(err)
	}
	r := model.AnalysisRun{ID: uuid.NewString(), FindingID: item.FindingID, BatchJobID: j.ID, BatchOrdinal: item.Ordinal, Status: "running", StartedAt: now, Input: json.RawMessage(`{}`)}
	if err := history.BeginAnalysis(ctx, cid, r); err != nil {
		t.Fatal(err)
	}
	if err := jobs.RecoverBatches(ctx); err != nil {
		t.Fatal(err)
	}
	j, err = jobs.GetBatch(ctx, j.ID)
	if err != nil || j.Status != "interrupted" || j.Interrupted != 2 {
		t.Fatal(j, err)
	}
	items, err := jobs.BatchItems(ctx, j.ID, 50, 0)
	if err != nil || !items[0].OutcomeUnknown || items[1].OutcomeUnknown {
		t.Fatal("unknown boundary lost", items, err)
	}
	r.Status = "succeeded"
	r.Analysis = &model.LLMAnalysis{Classification: "late"}
	if err := history.FinishAnalysis(ctx, r); err == nil {
		t.Fatal("late completion overwrote recovered state")
	}
	if item, err := jobs.ClaimBatchItem(ctx, j.ID); err != nil || item != nil {
		t.Fatal("recovery re-dispatched model", item, err)
	}
}

func TestLiveDurableBatchPersistenceFailureStopsFurtherEffects(t *testing.T) {
	d, _, history, s, cid, _, a := batchFixture(t, 2)
	ctx := context.Background()
	_, err := d.DB.Exec(`CREATE FUNCTION reject_batch_success() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN IF NEW.status='succeeded' THEN RAISE EXCEPTION 'fixture storage failure'; END IF; RETURN NEW; END $$; CREATE TRIGGER reject_batch_success BEFORE UPDATE ON finding_analysis_runs FOR EACH ROW EXECUTE FUNCTION reject_batch_success()`)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.DB.Exec(`DROP TRIGGER IF EXISTS reject_batch_success ON finding_analysis_runs;DROP FUNCTION IF EXISTS reject_batch_success()`)
	})
	j, err := s.StartAnalysisBatch(ctx, cid, "store-fail-key", model.AnalysisBatchInput{Mode: "reanalyze"})
	if err != nil {
		t.Fatal(err)
	}
	// A known model result stays pending while storage rejects it; later items cannot run.
	deadline := time.After(3 * time.Second)
	for a.calls.Load() == 0 {
		select {
		case <-deadline:
			t.Fatal("model was never invoked")
		case <-time.After(time.Millisecond):
		}
	}
	time.Sleep(250 * time.Millisecond)
	state, err := s.BatchJob(ctx, j.ID)
	if err != nil || state.Terminal() || a.calls.Load() != 1 {
		t.Fatal("persistence failure released the result or repeated work", state, err, a.calls.Load())
	}
	items, err := s.BatchJobItems(ctx, j.ID, 50, 0)
	if err != nil || items[0].AnalysisID == "" || items[0].Status != "running" {
		t.Fatal(items, err)
	}
	// Restoring storage saves the original result, then permits the next distinct item.
	if _, err := d.DB.Exec(`DROP TRIGGER reject_batch_success ON finding_analysis_runs; DROP FUNCTION reject_batch_success()`); err != nil {
		t.Fatal(err)
	}
	j = awaitBatch(t, s, j.ID)
	if j.Status != "completed" || j.Succeeded != 2 || a.calls.Load() != 2 {
		t.Fatal("stored outcome was lost or generation repeated", j, a.calls.Load())
	}
	r, err := history.GetAnalysis(ctx, items[0].FindingID, items[0].AnalysisID)
	if err != nil || r.Status != "succeeded" {
		t.Fatal(r, err)
	}
}

func TestLiveDurableBatchQuotaReservationAndGlobalLimit(t *testing.T) {
	d, jobs, history, _, cid, ids, _ := batchFixture(t, 2)
	ctx := context.Background()
	now := time.Now().UTC()
	create := func(campaign, key string) (*model.AnalysisJob, bool, error) {
		return jobs.CreateBatch(ctx, model.AnalysisJob{ID: uuid.NewString(), CampaignID: campaign, Status: "queued", Mode: "reanalyze", ModelRequested: "fixture", CreatedAt: now, UpdatedAt: now, DeadlineAt: now.Add(time.Minute)}, model.AnalysisBatchInput{}, key, "args")
	}
	j, _, err := create(cid, "limit-a")
	if err != nil {
		t.Fatal(err)
	}
	cid2, cid3 := uuid.NewString(), uuid.NewString()
	for _, id := range []string{cid2, cid3} {
		if _, err := d.DB.Exec(`INSERT INTO campaigns(id,name) VALUES($1,'limit')`, id); err != nil {
			t.Fatal(err)
		}
		if _, err := d.DB.Exec(`INSERT INTO findings(id,campaign_id,type,signature,method,endpoint) VALUES(gen_random_uuid(),$1,'SERVER_ERROR','limit','GET','/')`, id); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, id := range []string{cid2, cid3} {
			_, _ = d.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, id)
			_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, id)
		}
	})
	if _, _, err := create(cid2, "limit-b"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := create(cid3, "limit-c"); operations.PublicError(err).Code != "ANALYSIS_BUSY" {
		t.Fatal("global limit bypassed", err)
	}
	item, err := jobs.ClaimBatchItem(ctx, j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=used_bytes WHERE id`); err != nil {
		t.Fatal(err)
	}
	r := model.AnalysisRun{ID: uuid.NewString(), FindingID: item.FindingID, BatchJobID: j.ID, BatchOrdinal: item.Ordinal, Status: "running", StartedAt: now}
	if err := history.BeginAnalysis(ctx, cid, r); operations.PublicError(err).Code != "STORAGE_LIMIT" {
		t.Fatal("unreserved model call accepted", err)
	}
	items, err := jobs.BatchItems(ctx, j.ID, 50, 0)
	if err != nil || items[0].AnalysisID != "" || len(items) != len(ids) {
		t.Fatal("failed reservation left linked call", items, err)
	}
	if _, err := jobs.StopBatch(ctx, j.ID, "interrupted", "STORAGE_LIMIT", true); err != nil {
		t.Fatal("stop unavailable at quota", err)
	}
}

// An uncertain completion acknowledgement may be retried without changing history or counters.
func TestLiveAnalysisCompletionRecognizesCommittedOutcome(t *testing.T) {
	_, _, history, _, cid, ids, _ := batchFixture(t, 1)
	ctx := context.Background()
	now := time.Now().UTC()
	r := model.AnalysisRun{ID: uuid.NewString(), FindingID: ids[0], Status: "running", StartedAt: now, Input: json.RawMessage(`{}`)}
	if err := history.BeginAnalysis(ctx, cid, r); err != nil {
		t.Fatal(err)
	}
	r.Status, r.CompletedAt, r.Analysis = "succeeded", &now, &model.LLMAnalysis{Classification: "Unconfirmed Indicator"}
	for range 2 {
		if err := history.FinishAnalysis(ctx, r); err != nil {
			t.Fatal("same completion was rejected", err)
		}
	}
	r.Status, r.Analysis = "failed", nil
	if err := history.FinishAnalysis(ctx, r); operations.PublicError(err).Code != "ANALYSIS_STATE_CONFLICT" {
		t.Fatal("different outcome replaced a committed result", err)
	}
}
