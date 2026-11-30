package operations

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/model"
	"ffuuzz/internal/triage"
)

type backendCampaigns struct {
	CampaignStore
	id      string
	backend atomic.Value
	reads   atomic.Int32
}

func (s *backendCampaigns) GetByID(context.Context, string) (*model.Campaign, error) {
	s.reads.Add(1)
	return &model.Campaign{ID: s.id, Config: model.CampaignConfig{LLMBackend: s.backend.Load().(string)}}, nil
}

type backendFindings struct {
	FindingStore
	rows map[string]model.Finding
}

func (s backendFindings) GetByID(_ context.Context, id string) (*model.Finding, error) {
	f, ok := s.rows[id]
	if !ok {
		return nil, nil
	}
	return &f, nil
}

type backendAnalyzer struct {
	name  string
	calls atomic.Int32
}

func (a *backendAnalyzer) AnalysisIdentity() (string, string) { return a.name, "fixture-prompt" }
func (a *backendAnalyzer) AnalyzeEvidence(context.Context, *model.FindingEvidence) (*model.LLMAnalysis, error) {
	a.calls.Add(1)
	return &model.LLMAnalysis{Classification: "Unconfirmed Indicator", ModelUsed: a.name}, nil
}

type backendBatchStore struct {
	BatchStore
	mu               sync.Mutex
	job              model.AnalysisJob
	items            []model.AnalysisJobItem
	key, fingerprint string
	onCreate         func()
}

func (s *backendBatchStore) LookupAnalysisBatch(_ context.Context, key, fingerprint string) (*model.AnalysisJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if key != s.key {
		return nil, nil
	}
	if fingerprint != s.fingerprint {
		return nil, Fail("IDEMPOTENCY_CONFLICT", "changed arguments", KindConflict)
	}
	j := s.job
	return &j, nil
}
func (s *backendBatchStore) CreateBatch(_ context.Context, j model.AnalysisJob, in model.AnalysisBatchInput, key, fingerprint string) (*model.AnalysisJob, bool, error) {
	s.mu.Lock()
	s.job = j
	s.key, s.fingerprint = key, fingerprint
	for i, id := range in.FindingIDs {
		s.items = append(s.items, model.AnalysisJobItem{JobID: j.ID, FindingID: id, Ordinal: i, Status: "queued"})
	}
	s.mu.Unlock()
	if s.onCreate != nil {
		s.onCreate()
	}
	return &j, true, nil
}
func (s *backendBatchStore) GetBatch(context.Context, string) (*model.AnalysisJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	j := s.job
	return &j, nil
}
func (s *backendBatchStore) ClaimBatchItem(context.Context, string) (*model.AnalysisJobItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.items {
		if s.items[i].Status == "queued" {
			s.items[i].Status = "running"
			item := s.items[i]
			return &item, nil
		}
	}
	s.job.Status = "completed"
	return nil, nil
}
func (s *backendBatchStore) BatchItems(_ context.Context, _ string, limit, offset int) ([]model.AnalysisJobItem, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if offset >= len(s.items) {
		return nil, nil
	}
	return append([]model.AnalysisJobItem(nil), s.items[offset:min(offset+limit, len(s.items))]...), nil
}
func (s *backendBatchStore) StopBatch(_ context.Context, _ string, status, code string, _ bool) (*model.AnalysisJob, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.job.Terminal() {
		s.job.Status, s.job.ErrorCode = status, code
	}
	j := s.job
	return &j, nil
}

type backendHistory struct {
	rootCauseHistory
	batch *backendBatchStore
}

func (h *backendHistory) FinishAnalysis(ctx context.Context, r model.AnalysisRun) error {
	if err := h.rootCauseHistory.FinishAnalysis(ctx, r); err != nil {
		return err
	}
	if h.batch != nil && r.BatchJobID != "" {
		h.batch.mu.Lock()
		h.batch.items[r.BatchOrdinal].Status = r.Status
		h.batch.items[r.BatchOrdinal].AnalysisID = r.ID
		h.batch.mu.Unlock()
	}
	return nil
}

// The shared fixture contains verified local evidence, never a model or HTTP target.
func backendEvidence(t *testing.T, campaign string) (backendFindings, ArtifactStore, string, []string) {
	t.Helper()
	dir := t.TempDir()
	findings := backendFindings{rows: map[string]model.Finding{}}
	artifacts := map[string]model.Artifact{}
	var ids []string
	for i := 0; i < 2; i++ {
		id := uuid.NewString()
		artifactID := uuid.NewString()
		ids = append(ids, id)
		findings.rows[id] = model.Finding{ID: id, CampaignID: campaign, ArtifactID: artifactID, Type: model.FindingServerError}
		payload := model.ArtifactPayload{FindingID: id, CampaignID: campaign, Session: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "GET", Path: "/fixture"}, Response: model.ResponseData{Status: 500}}}}}
		data, _ := json.Marshal(payload)
		path := campaign + "/" + id + ".json"
		if err := artifactio.Write(context.Background(), dir, path, data); err != nil {
			t.Fatal(err)
		}
		artifacts[id] = model.Artifact{ID: artifactID, FindingID: id, State: "READY", FilePath: path, SizeBytes: int64(len(data)), SHA256: artifactio.Digest(data)}
	}
	return findings, reportArtifactStoreFunc(func(_ context.Context, id string) (*model.Artifact, error) { a := artifacts[id]; return &a, nil }), dir, ids
}

func TestNamedBackendSingleAndBatchFreezeAtAcceptance(t *testing.T) {
	for _, batch := range []bool{false, true} {
		t.Run(map[bool]string{false: "single_durable", true: "batch"}[batch], func(t *testing.T) {
			campaign := &backendCampaigns{id: uuid.NewString()}
			campaign.backend.Store("local")
			findings, artifacts, dir, ids := backendEvidence(t, campaign.id)
			a, b := &backendAnalyzer{name: "fixture/a"}, &backendAnalyzer{name: "fixture/b"}
			store := &backendBatchStore{onCreate: func() { campaign.backend.Store("other") }}
			history := &backendHistory{batch: store}
			var resolved atomic.Int32
			var ledger Ledger = NewMemoryLedger()
			if !batch {
				ledger = &switchingLedger{MemoryLedger: NewMemoryLedger(), onClaim: func() { campaign.backend.Store("other") }}
			}
			s := NewEphemeral(Config{Ledger: ledger, Campaigns: campaign, Findings: findings, Artifacts: artifacts, ArtifactDir: dir, AnalysisHistory: history, BatchJobs: store, ResolveLLM: func(id string) (Analyzer, ReportGenerator, error) {
				resolved.Add(1)
				if id == "local" {
					return a, nil, nil
				}
				return b, nil, nil
			}})
			if batch {
				job, err := s.StartAnalysisBatch(context.Background(), campaign.id, "frozen-batch", model.AnalysisBatchInput{Mode: "reanalyze", FindingIDs: ids})
				if err != nil || job.ModelRequested != "fixture/a" {
					t.Fatal(job, err)
				}
				// Wait through service ownership rather than racing history reads.
				deadline := time.After(2 * time.Second)
				for {
					store.mu.Lock()
					terminal := store.job.Terminal()
					store.mu.Unlock()
					if terminal {
						break
					}
					select {
					case <-deadline:
						t.Fatal("batch did not complete")
					case <-time.After(time.Millisecond):
					}
				}
			} else {
				// Delay the generic durable receipt, changing the campaign after lookup.
				operation, err := s.SubmitFindingAnalysis(context.Background(), "single-frozen", map[string]string{"finding": ids[0]}, ids[0])
				if err != nil {
					t.Fatal(err)
				}
				deadline := time.After(2 * time.Second)
				for {
					receipt, _ := s.Operation(context.Background(), operation.ID)
					if receipt.State().Terminal() {
						break
					}
					select {
					case <-deadline:
						t.Fatal("single analysis did not complete")
					case <-time.After(time.Millisecond):
					}
				}
			}
			if err := s.Close(context.Background()); err != nil {
				t.Fatal(err)
			}
			want := int32(1)
			if batch {
				want = 2
			}
			if a.calls.Load() != want || b.calls.Load() != 0 || resolved.Load() != 1 || campaign.reads.Load() != 1 {
				t.Fatal("backend was re-resolved", a.calls.Load(), b.calls.Load(), resolved.Load(), campaign.reads.Load())
			}
			if len(history.runs) != int(want) {
				t.Fatal(history.runs)
			}
			for _, run := range history.runs {
				if run.Status != "succeeded" || run.ModelRequested != "fixture/a" || run.ModelUsed != "fixture/a" {
					t.Fatal(run)
				}
			}
			if batch {
				// A repeated key reads its receipt even after all providers are disabled.
				s.backendRegistry.cfg.ResolveLLM = func(string) (Analyzer, ReportGenerator, error) {
					t.Error("receipt consulted disabled backend")
					return nil, nil, errors.New("disabled")
				}
				if _, err := s.StartAnalysisBatch(context.Background(), campaign.id, "frozen-batch", model.AnalysisBatchInput{Mode: "reanalyze", FindingIDs: ids}); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

type switchingLedger struct {
	*MemoryLedger
	onClaim func()
}

func (l *switchingLedger) Claim(ctx context.Context, o Operation) (*Operation, bool, error) {
	v, created, err := l.MemoryLedger.Claim(ctx, o)
	if created && l.onClaim != nil {
		l.onClaim()
	}
	return v, created, err
}

type backendReportGenerator struct {
	name  string
	calls atomic.Int32
}

func (g *backendReportGenerator) ModelIdentity() string { return g.name }
func (g *backendReportGenerator) GenerateReport(context.Context, []triage.LLMReportInput) (string, error) {
	g.calls.Add(1)
	return "Synthetic advisory report", nil
}

type backendReportStore struct {
	LLMReportStore
	mu       sync.Mutex
	row      model.LLMReport
	onCreate func()
}

func (s *backendReportStore) LookupLLMReport(_ context.Context, key string) (*model.LLMReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.row.KeyHash != key {
		return nil, nil
	}
	r := s.row
	return &r, nil
}
func (s *backendReportStore) CreateLLMReport(_ context.Context, r model.LLMReport) (*model.LLMReport, bool, error) {
	s.mu.Lock()
	s.row = r
	s.mu.Unlock()
	if s.onCreate != nil {
		s.onCreate()
	}
	return &r, true, nil
}
func (s *backendReportStore) ClaimLLMReport(context.Context, string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.row.Status = "running"
	return true, nil
}
func (s *backendReportStore) FinishLLMReport(_ context.Context, r model.LLMReport) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.row = r
	return nil
}
func (s *backendReportStore) GetLLMReport(context.Context, string) (*model.LLMReport, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.row
	return &r, nil
}

func TestNamedBackendReportFreezeAndDisabledReceipt(t *testing.T) {
	snapshot := operationReportSnapshot()
	campaign := &backendCampaigns{id: snapshot.Campaign.ID}
	campaign.backend.Store("local")
	a, b := &backendReportGenerator{name: "fixture/a"}, &backendReportGenerator{name: "fixture/b"}
	store := &backendReportStore{onCreate: func() { campaign.backend.Store("other") }}
	var resolved atomic.Int32
	s := NewEphemeral(Config{Campaigns: campaign, Reports: reportStoreFunc(func(context.Context, string) (*model.CampaignReportSnapshot, error) { return &snapshot, nil }), LLMReports: store, ResolveLLM: func(id string) (Analyzer, ReportGenerator, error) {
		resolved.Add(1)
		if id == "local" {
			return nil, a, nil
		}
		return nil, b, nil
	}})
	job, err := s.StartLLMReport(context.Background(), campaign.id, "report-frozen", model.LLMReportInput{})
	if err != nil {
		t.Fatal(err)
	}
	// Wait for the model effect before shutting down its service lifetime.
	deadline := time.After(2 * time.Second)
	for {
		r, _ := store.GetLLMReport(context.Background(), job.ID)
		if r.Status == "succeeded" {
			break
		}
		select {
		case <-deadline:
			t.Fatal("report did not complete", r)
		case <-time.After(time.Millisecond):
		}
	}
	if err := s.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	r, _ := store.GetLLMReport(context.Background(), job.ID)
	if a.calls.Load() != 1 || b.calls.Load() != 0 || resolved.Load() != 1 || r.ModelRequested != "fixture/a" || r.ModelUsed != "fixture/a" {
		t.Fatal(r, resolved.Load())
	}
	s.backendRegistry.cfg.ResolveLLM = func(string) (Analyzer, ReportGenerator, error) {
		t.Error("receipt consulted disabled profile")
		return nil, nil, errors.New("disabled")
	}
	if same, err := s.StartLLMReport(context.Background(), campaign.id, "report-frozen", model.LLMReportInput{}); err != nil || same.ID != job.ID {
		t.Fatal(same, err)
	}
}

func TestBackendValidationAndIdentityMismatch(t *testing.T) {
	s := NewEphemeral(Config{ResolveLLM: func(string) (Analyzer, ReportGenerator, error) { return nil, nil, errors.New("PRIVATE_URL_KEY") }, LLMBackends: []model.LLMBackendInfo{{ID: "local", Enabled: true}, {ID: "off"}}})
	defer func() { _ = s.Close(context.Background()) }()
	for id, want := range map[string]string{"BAD SECRET": "INVALID_LLM_BACKEND", "absent": "LLM_BACKEND_UNKNOWN", "off": "LLM_BACKEND_DISABLED", "local": "LLM_BACKEND_UNAVAILABLE"} {
		_, _, err := s.resolveLLMBackend(id)
		if PublicError(err).Code != want || strings.Contains(err.Error(), "PRIVATE") {
			t.Fatal(id, err)
		}
	}
	copy := s.LLMBackends()
	copy[0].ID = "changed"
	if s.LLMBackends()[0].ID != "local" {
		t.Fatal("profile list aliases config")
	}
	a := &backendAnalyzer{name: "fixture/a"}
	frozen := freezeAnalyzer(a, "campaign")
	a.name = "fixture/b"
	if _, err := frozen.AnalyzeEvidence(context.Background(), &model.FindingEvidence{}); PublicError(err).Code != "LLM_MODEL_MISMATCH" || a.calls.Load() != 0 {
		t.Fatal(err)
	}
}
