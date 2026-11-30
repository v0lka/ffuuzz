package db

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Inject acknowledgement loss around production SQL, without repeating model calls.
type analysisAcknowledgementStore struct {
	*LearningStore
	commitFirst bool
	begins      atomic.Int32
	finishes    atomic.Int32
}

func (s *analysisAcknowledgementStore) BeginAnalysis(ctx context.Context, campaign string, run model.AnalysisRun) error {
	first := s.begins.Add(1) == 1
	if first && !s.commitFirst {
		return errors.New("insert acknowledgement unavailable")
	}
	if err := s.LearningStore.BeginAnalysis(ctx, campaign, run); err != nil {
		return err
	}
	if first {
		return errors.New("committed insert acknowledgement lost")
	}
	return nil
}

func (s *analysisAcknowledgementStore) FinishAnalysis(ctx context.Context, run model.AnalysisRun) error {
	if err := s.LearningStore.FinishAnalysis(ctx, run); err != nil {
		return err
	}
	if s.finishes.Add(1) == 1 {
		return errors.New("committed completion acknowledgement lost")
	}
	return nil
}

func TestLiveSingleAnalysisAcceptanceReceipts(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	campaign, finding := uuid.NewString(), uuid.NewString()
	if _, err := d.DB.Exec(`INSERT INTO campaigns(id,name) VALUES($1,'analysis acceptance')`, campaign); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		// Findings deliberately prevent deleting a campaign before its evidence history.
		if _, err := d.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, campaign); err != nil {
			t.Error("clean analysis findings", err)
		}
		if _, err := d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, campaign); err != nil {
			t.Error("clean analysis campaign", err)
		}
	})
	if _, err := d.DB.Exec(`INSERT INTO findings(id,campaign_id,type,signature,method,endpoint) VALUES($1,$2,'SERVER_ERROR','acceptance','GET','/fixture')`, finding, campaign); err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	path := filepath.Join(campaign, finding+".json")
	data, err := json.Marshal(model.ArtifactPayload{FindingID: finding, CampaignID: campaign, Session: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/fixture"}, Response: model.ResponseData{Status: 500}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := artifactio.Write(ctx, root, path, data); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`INSERT INTO artifacts(finding_id,file_path,state,size_bytes,sha256) VALUES($1,$2,'READY',$3,$4)`, finding, path, len(data), artifactio.Digest(data)); err != nil {
		t.Fatal(err)
	}
	history := NewLearningStore(d.DB)
	for _, committed := range []bool{false, true} {
		t.Run(map[bool]string{false: "before_commit", true: "after_commit"}[committed], func(t *testing.T) {
			faults := &analysisAcknowledgementStore{LearningStore: history, commitFirst: committed}
			analyzer := &batchTestAnalyzer{}
			s := operations.NewEphemeral(operations.Config{Findings: NewFindingStore(d.DB, zerolog.Nop()), Campaigns: NewCampaignStore(d.DB, zerolog.Nop()), Artifacts: NewArtifactStore(d.DB, zerolog.Nop()), ArtifactDir: root, Analyzer: analyzer, AnalysisHistory: faults})
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			if _, err := s.AnalyzeFinding(ctx, finding); err == nil || analyzer.calls.Load() != 0 {
				t.Fatal("uncertain acceptance invoked the model", err, analyzer.calls.Load())
			}
			var total, interrupted, reserved int
			if err := d.DB.QueryRow(`SELECT COUNT(*),COUNT(*) FILTER(WHERE status='interrupted' AND data->>'error_code'='ACCEPTANCE_FAILED' AND input_json<>''),COUNT(*) FILTER(WHERE data ? '_reserve') FROM finding_analysis_runs WHERE finding_id=$1`, finding).Scan(&total, &interrupted, &reserved); err != nil {
				t.Fatal(err)
			}
			if total != 1 || interrupted != 1 || reserved != 0 || faults.finishes.Load() != 2 {
				t.Fatal("history or reservation was stranded", total, interrupted, reserved, faults.finishes.Load())
			}
			if _, err := d.DB.Exec(`DELETE FROM finding_analysis_runs WHERE finding_id=$1`, finding); err != nil {
				t.Fatal(err)
			}
		})
	}

	// An identical retry preserves one reservation; altered or terminal receipts cannot reopen it.
	run := model.AnalysisRun{ID: uuid.NewString(), FindingID: finding, Status: "running", StartedAt: time.Now().UTC(), Input: json.RawMessage(`{"state":"ready"}`)}
	for range 2 {
		if err := history.BeginAnalysis(ctx, campaign, run); err != nil {
			t.Fatal("identical acceptance retry failed", err)
		}
	}
	changed := run
	changed.Input = json.RawMessage(`{"state":"changed"}`)
	if err := history.BeginAnalysis(ctx, campaign, changed); operations.PublicError(err).Kind != operations.KindConflict {
		t.Fatal("different input reused accepted ID", err)
	}
	completed := run
	now := time.Now().UTC()
	completed.Status, completed.ErrorCode, completed.CompletedAt, completed.Input = "interrupted", "ACCEPTANCE_FAILED", &now, nil
	if err := history.FinishAnalysis(ctx, completed); err != nil {
		t.Fatal(err)
	}
	if err := history.BeginAnalysis(ctx, campaign, run); operations.PublicError(err).Kind != operations.KindConflict {
		t.Fatal("terminal receipt reopened", err)
	}
	stored, err := history.GetAnalysis(ctx, finding, run.ID)
	if err != nil || stored == nil || string(stored.Input) != string(run.Input) || stored.Status != "interrupted" {
		t.Fatal("frozen input changed", stored, err)
	}
	// Deleting the source before acceptance is a definite rejection, not an outage.
	run.ID, run.FindingID = uuid.NewString(), uuid.NewString()
	if err := history.BeginAnalysis(ctx, campaign, run); operations.PublicError(err).Kind != operations.KindNotFound {
		t.Fatal("missing source was classified as uncertain acceptance", err)
	}
}
