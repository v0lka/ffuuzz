package db

import (
	"context"
	"errors"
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

func TestLiveQueuedArtifactReceiptAndStop(t *testing.T) {
	d := performanceDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	logger := zerolog.Nop()
	rs, cs, fs, as := NewRecordingStore(d.DB, logger), NewCampaignStore(d.DB, logger), NewFindingStore(d.DB, logger), NewArtifactStore(d.DB, logger)
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(500) }))
	defer target.Close()
	id := uuid.NewString()
	session := model.RecordingSession{ID: id, SchemaVersion: 1, CreatedAt: time.Now(), Target: model.TargetInfo{Scheme: "http", Host: "async.invalid", Port: 80, Path: "/test"}, Entries: []model.Exchange{{RequestID: "test", Request: model.RequestData{Method: "GET", Path: "/test"}}}}
	if _, err := rs.Upsert(ctx, session); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM recordings WHERE id=$1`, id) })
	for _, fail := range []bool{false, true} {
		c := model.Campaign{ID: uuid.NewString(), Name: "async acceptance", Status: model.CampaignCreated, CreatedAt: time.Now(), UpdatedAt: time.Now(), RecordingIDs: []string{id}, Config: model.CampaignConfig{Target: model.TargetURL{BaseURL: target.URL}, Limits: model.CampaignLimits{Workers: 1, MaxTests: 1, ReqTimeoutMs: 1000}, Anomaly: model.AnomalyConfig{Detect5xx: true}}}
		if err := cs.Create(ctx, c); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_, _ = d.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, c.ID)
			_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, c.ID)
		})
		dir := t.TempDir()
		budget, err := artifactio.NewBudget(dir, 1<<20, 10)
		if err != nil {
			t.Fatal(err)
		}
		entered, release := make(chan struct{}), make(chan struct{})
		var releaseOnce sync.Once
		unblock := func() { releaseOnce.Do(func() { close(release) }) }
		t.Cleanup(unblock)
		pubCfg := model.DefaultArtifactPipelineConfig()
		pubCfg.Enabled = true
		e := engine.NewEngine(cs, fs, as, corpus.NewManager(rs, logger), dir, logger, engine.WithArtifactWriter(func(ctx context.Context, path string, data []byte) error {
			close(entered)
			<-release
			if fail {
				return model.ErrStorageLimit
			}
			return budget.Write(ctx, path, data)
		}), engine.WithArtifactPipeline(pubCfg))
		if err := e.StartCampaign(ctx, &c); err != nil {
			t.Fatal(err)
		}
		select {
		case <-entered:
		case <-ctx.Done():
			t.Fatal(ctx.Err())
		}
		findings, err := fs.ListAll(ctx, c.ID, "", "", nil, 10, 0)
		if err != nil || len(findings) != 1 {
			t.Fatal("finding not committed before queue", len(findings), err)
		}
		a, err := as.GetByFindingID(ctx, findings[0].ID)
		if err != nil || a == nil || a.State != "PENDING" {
			t.Fatal("missing durable pending receipt", a, err)
		}
		if _, err := artifactio.Read(ctx, dir, a.FilePath); err == nil {
			t.Fatal("file present before write")
		}
		short, done := context.WithTimeout(ctx, 20*time.Millisecond)
		if err := e.StopAll(short); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatal("shutdown returned before evidence", err)
		}
		done()
		unblock()
		if err := e.StopAll(ctx); err != nil {
			t.Fatal(err)
		}
		a, err = as.GetByFindingID(ctx, findings[0].ID)
		if err != nil {
			t.Fatal(err)
		}
		stored, err := cs.GetByID(ctx, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		stats := stored.Execution.Artifacts
		if !stats.Available || !stats.Closed || stats.Pending != 0 || stats.Accepted != 1 {
			t.Fatal("final queue counters lost", stats)
		}
		if fail {
			if a.State != "FAILED" || a.ErrorCode != "WRITE_FAILED" || stored.Status != model.CampaignFailed || stats.Failed != 1 {
				t.Fatal(a, stored.Status, stats)
			}
		} else {
			if a.State != "READY" || stored.Status != model.CampaignStopped || stats.Published != 1 {
				t.Fatal(a, stored.Status, stats)
			}
			if _, err := artifactio.ReadVerified(ctx, dir, a.FilePath, a.SizeBytes, a.SHA256); err != nil {
				t.Fatal("published artifact failed integrity", err)
			}
		}
	}
}
