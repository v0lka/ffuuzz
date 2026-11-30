package db

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
)

// SQL admission remains atomic across concurrent callers and existing quota guards.
func TestLiveLLMReportAdmissionRecoveryQuotaAndMigration(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	cid := uuid.NewString()
	if _, err := d.DB.Exec(`INSERT INTO campaigns(id,name) VALUES($1,'LLM report storage')`, cid); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.DB.Exec(`UPDATE storage_budget SET max_bytes=1073741824,max_rows=1000000 WHERE id`)
		_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, cid)
	})
	s := NewLLMReportStore(d.DB)
	makeJob := func(key string) model.LLMReport {
		now := time.Now().UTC()
		input := []byte(`[{"ID":"fixture"}]`)
		return model.LLMReport{ID: uuid.NewString(), CampaignID: cid, Status: "queued", Advisory: true, Selected: 1, SourceAsOf: now, CreatedAt: now, UpdatedAt: now, DeadlineAt: now.Add(time.Minute), Input: input, InputSHA256: fmt.Sprintf("%x", sha256.Sum256(input)), PromptVersion: "report-fixture-v1", ModelRequested: "fixture", KeyHash: key, Fingerprint: strings.Repeat("a", 64)}
	}
	type outcome struct {
		row     *model.LLMReport
		created bool
		err     error
	}
	results := make(chan outcome, 16)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Go(func() {
			r, created, err := s.CreateLLMReport(ctx, makeJob("same-key"))
			results <- outcome{r, created, err}
		})
	}
	wg.Wait()
	close(results)
	created := 0
	id := ""
	for result := range results {
		if result.err != nil {
			t.Fatal(result.err)
		}
		if id != "" && id != result.row.ID {
			t.Fatal("concurrent retry duplicated job")
		}
		id = result.row.ID
		if result.created {
			created++
		}
	}
	if created != 1 {
		t.Fatal("expected one durable acceptance", created)
	}
	bad := makeJob("same-key")
	bad.Fingerprint = strings.Repeat("b", 64)
	if _, _, err := s.CreateLLMReport(ctx, bad); operations.PublicError(err).Code != "IDEMPOTENCY_CONFLICT" {
		t.Fatal("fingerprint conflict accepted")
	}
	if _, err := s.CancelLLMReport(ctx, id); err != nil {
		t.Fatal(err)
	}
	if claimed, err := s.ClaimLLMReport(ctx, id); err != nil || claimed {
		t.Fatal("cancelled queued job reached dispatch", err)
	}
	// Independent unique submissions are capped globally, not by process memory.
	results = make(chan outcome, 8)
	for i := 0; i < 8; i++ {
		wg.Go(func() {
			r, created, err := s.CreateLLMReport(ctx, makeJob(uuid.NewString()))
			results <- outcome{r, created, err}
		})
	}
	wg.Wait()
	close(results)
	active := []*model.LLMReport{}
	for result := range results {
		if result.err == nil {
			active = append(active, result.row)
		} else if operations.PublicError(result.err).Code != "LLM_REPORT_BUSY" {
			t.Fatal(result.err)
		}
	}
	if len(active) != 2 {
		t.Fatal("global admission cap failed", len(active))
	}
	if claimed, err := s.ClaimLLMReport(ctx, active[0].ID); err != nil || !claimed {
		t.Fatal("claim failed", err)
	}
	if claimed, err := s.ClaimLLMReport(ctx, active[0].ID); err != nil || claimed {
		t.Fatal("job claimed twice", err)
	}
	// Accepted jobs must still reach a terminal state at the exact storage limit.
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=used_bytes,max_rows=used_rows WHERE id`); err != nil {
		t.Fatal(err)
	}
	if err := s.Recover(ctx); err != nil {
		t.Fatal(err)
	}
	for i, r := range active {
		current, err := s.GetLLMReport(ctx, r.ID)
		if err != nil || current.Status != "interrupted" || current.ErrorCode != "RESTARTED" || current.OutcomeUnknown != (i == 0) {
			t.Fatal("restart lost uncertainty", err)
		}
		r.Status, r.Content = "succeeded", "late result"
		if err = s.FinishLLMReport(ctx, *r); err != nil {
			t.Fatal(err)
		}
		current, err = s.GetLLMReport(ctx, r.ID)
		if err != nil || current.Status != "interrupted" || current.Content != "" {
			t.Fatal("late worker overwrote recovery", err)
		}
	}
	assertBatchQuota(t, d)
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=1073741824,max_rows=1000000 WHERE id`); err != nil {
		t.Fatal(err)
	}
	completion, _, err := s.CreateLLMReport(ctx, makeJob("reserved-completion"))
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := s.ClaimLLMReport(ctx, completion.ID); err != nil || !ok {
		t.Fatal("completion claim failed", err)
	}
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=used_bytes,max_rows=used_rows WHERE id`); err != nil {
		t.Fatal(err)
	}
	completion.Status, completion.Content, completion.ModelUsed = "succeeded", strings.Repeat("observation\n", 2700), "fixture"
	if err := s.FinishLLMReport(ctx, *completion); err != nil {
		t.Fatal("accepted result could not finish at capacity", err)
	}
	assertBatchQuota(t, d)
	if _, _, err := s.CreateLLMReport(ctx, makeJob("quota-new")); operations.PublicError(err).Code != "STORAGE_LIMIT" {
		t.Fatal("report bypassed storage quota", err)
	}
	if _, created, err := s.CreateLLMReport(ctx, makeJob("same-key")); err != nil || created {
		t.Fatal("retry failed at quota", err)
	}
	assertBatchQuota(t, d)
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=1073741824,max_rows=1000000 WHERE id`); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"027_llm_reports.down.sql", "027_llm_reports.up.sql"} {
		body, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = d.DB.Exec(string(body)); err != nil {
			t.Fatal(err)
		}
		assertBatchQuota(t, d)
	}
}
