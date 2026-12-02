package db

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/corpus"
	"ffuuzz/internal/engine"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

func TestLiveGroupedArtifactsDrainAndRetainIndividualReceipts(t *testing.T) {
	d := performanceDatabase(t)
	logger := zerolog.Nop()
	rs, cs, fs, as := NewRecordingStore(d.DB, logger), NewCampaignStore(d.DB, logger), NewFindingStore(d.DB, logger), NewArtifactStore(d.DB, logger)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer target.Close()
	ids := make([]string, 32)
	for i := range ids {
		id := uuid.NewString()
		ids[i] = id
		session := model.RecordingSession{ID: id, SchemaVersion: 1, CreatedAt: time.Now(), Target: model.TargetInfo{Scheme: "http", Host: "batch.invalid", Port: 80, Path: fmt.Sprintf("/endpoint-%x", i)}, Entries: []model.Exchange{{RequestID: id, Request: model.RequestData{Method: "GET", Path: fmt.Sprintf("/endpoint-%x", i)}}}}
		if _, err := rs.Upsert(ctx, session); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM recordings WHERE id=$1`, id) })
	}
	for _, fail := range []bool{false, true} {
		c := model.Campaign{ID: uuid.NewString(), Name: "grouped acceptance", Status: model.CampaignCreated, CreatedAt: time.Now(), UpdatedAt: time.Now(), RecordingIDs: ids, Config: model.CampaignConfig{Target: model.TargetURL{BaseURL: target.URL}, Limits: model.CampaignLimits{Workers: 4, MaxTests: 32, ReqTimeoutMs: 1000, MinTestsPerEndpoint: 1}, Anomaly: model.AnomalyConfig{Detect5xx: true}}}
		if err := cs.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = d.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, c.ID)
			_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, c.ID)
		})
		dir := t.TempDir()
		budget, err := artifactio.NewBudget(dir, 1<<20, 100)
		if err != nil {
			t.Fatal(err)
		}
		entered, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		unblock := func() { once.Do(func() { close(release) }) }
		t.Cleanup(unblock)
		cfg := model.DefaultArtifactPipelineConfig()
		cfg.Enabled = true
		calls, largest := 0, 0 // owned by the single publisher until StopAll
		e := engine.NewEngine(cs, fs, as, corpus.NewManager(rs, logger), dir, logger, engine.WithFindingBatching(true), engine.WithArtifactPipeline(cfg), engine.WithArtifactWriter(budget.Write), engine.WithArtifactBatchWriter(func(items []artifactio.Publication) []error {
			calls++
			largest = max(largest, len(items))
			if calls == 1 {
				close(entered)
				<-release
			}
			results := budget.WriteBatch(items)
			if fail && calls == 2 {
				// A partial batch error must not turn other files into failures.
				results[0] = model.ErrStorageLimit
			}
			return results
		}))
		if err := e.StartCampaign(ctx, &c); err != nil {
			t.Fatal(err)
		}
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		// Hold the first disk operation until several durable PENDING receipts
		// exist. This guarantees the acceptance test exercises a real group.
		for {
			var pending int
			if err := d.DB.GetContext(ctx, &pending, `SELECT count(*) FROM artifacts a JOIN findings f ON f.id=a.finding_id WHERE f.campaign_id=$1 AND a.state='PENDING'`, c.ID); err != nil {
				t.Fatal(err)
			}
			if pending >= 8 {
				break
			}
			select {
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			case <-time.After(time.Millisecond):
			}
		}
		short, done := context.WithTimeout(ctx, 20*time.Millisecond)
		if err := e.StopAll(short); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("returned before group committed", err)
		}
		done()
		unblock()
		if err := e.StopAll(ctx); err != nil {
			t.Fatal(err)
		}
		stored, err := cs.GetByID(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		s := stored.Execution.Artifacts
		if s.Batches != int64(calls) || s.PeakBatch != largest || largest < 2 || largest > artifactio.MaxBatchFiles || s.Pending != 0 || !s.Closed || s.Accepted != s.Published+s.Failed {
			t.Fatal("group counters/draining lost", s, calls, largest)
		}
		want := model.CampaignStopped
		if fail {
			want = model.CampaignFailed
		}
		if stored.Status != want || (fail && s.Failed != 1) || (!fail && s.Failed != 0) {
			t.Fatal(stored.Status, s)
		}
		findings, err := fs.ListAll(ctx, c.ID, "", "", nil, 100, 0)
		if err != nil || len(findings) < int(s.Accepted) {
			t.Fatal("lost durable findings", len(findings), s.Accepted, err)
		}
		ready, failed := int64(0), int64(0)
		for _, f := range findings {
			a, err := as.GetByFindingID(ctx, f.ID)
			if err != nil || a == nil || a.State == "PENDING" {
				t.Fatal("receipt not finalized", a, err)
			}
			if a.State == "READY" {
				ready++
				if _, err := artifactio.ReadVerified(ctx, dir, a.FilePath, a.SizeBytes, a.SHA256); err != nil {
					t.Fatal(err)
				}
			} else {
				failed++
			}
		}
		if ready != s.Published || failed != s.Failed {
			t.Fatal("individual receipts and group outcomes diverged", ready, failed, s)
		}
	}
}
