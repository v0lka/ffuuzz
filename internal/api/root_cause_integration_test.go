package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/config"
	"ffuuzz/internal/db"
	"ffuuzz/internal/llm"
	mcpapi "ffuuzz/internal/mcp"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"ffuuzz/internal/triage"
	"github.com/google/uuid"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog"
)

type rootCauseAcceptance struct {
	d                 *db.Database
	s                 *Server
	service           *operations.Service
	history           *db.LearningStore
	campaign, finding string
	calls, mode       atomic.Int32
}

// The real adapter and PostgreSQL exercise only synthetic, locally owned evidence.
func newRootCauseAcceptance(t *testing.T, providers ...triage.LLMProvider) *rootCauseAcceptance {
	t.Helper()
	f := &rootCauseAcceptance{d: triageAcceptanceDB(t), campaign: uuid.NewString(), finding: uuid.NewString()}
	if _, err := f.d.DB.Exec(`INSERT INTO campaigns(id,name,status)VALUES($1,'Root cause fixture','FINISHED');`, f.campaign); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.DB.Exec(`INSERT INTO findings(id,campaign_id,type,status,signature,method,endpoint,severity,llm_analysis)VALUES($1,$2,'SERVER_ERROR','CONFIRMED','root-fixture','POST','/PRIVATE_ROUTE','HIGH','{"classification":"legacy retained","severity":"LOW"}'::jsonb)`, f.finding, f.campaign); err != nil {
		t.Fatal(err)
	}
	dir, artifactID := t.TempDir(), uuid.NewString()
	payload := model.ArtifactPayload{FindingID: f.finding, CampaignID: f.campaign, Session: model.RecordingSession{Entries: []model.Exchange{{Request: model.RequestData{Method: "POST", Path: "/PRIVATE_ROUTE", Query: "token=PRIVATE_QUERY", Headers: http.Header{"Authorization": {"PRIVATE_AUTH"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte("PRIVATE_REQUEST"))}, Response: model.ResponseData{Status: 500, BodyB64: base64.StdEncoding.EncodeToString([]byte("SQLSTATE PRIVATE_DB_QUERY /PRIVATE_STACK_FILE"))}}}}}
	data, _ := json.Marshal(payload)
	name := f.campaign + "/" + f.finding + ".json"
	if err := artifactio.Write(context.Background(), dir, name, data); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.DB.Exec(`INSERT INTO artifacts(id,finding_id,file_path,size_bytes,state,sha256)VALUES($1,$2,$3,$4,'READY',$5)`, artifactID, f.finding, name, len(data), artifactio.Digest(data)); err != nil {
		t.Fatal(err)
	}
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		data, err := io.ReadAll(io.LimitReader(r.Body, 128<<10))
		if err != nil || strings.Contains(string(data), "PRIVATE_") || !strings.Contains(string(data), "root_cause") || !strings.Contains(string(data), "sqlstate") {
			t.Error("private traffic or incomplete evidence reached model adapter")
		}
		root := `{"category":"database_error","confidence":0.55,"summary":"MODEL_PROSE_CANARY <script>window.ROOT_EXECUTED=true</script>","evidence":[{"source":"candidate_response.body.diagnostics[0]","marker":"sqlstate"}]}`
		switch f.mode.Load() {
		case 1:
			root = strings.Replace(root, "diagnostics[0]", "diagnostics[1]", 1)
		case 2:
			root = `{"category":"unknown","confidence":0,"summary":"Unknown error cause","evidence":[]}`
		case 3:
			root = strings.Replace(root, "database_error", "resource_limit", 1)
		}
		content := `{"classification":"Unconfirmed Indicator","severity":"LOW","confidence":0.4,"exploitability":"Not established","remediation":"Review local evidence","description":"An error marker was observed"`
		if f.mode.Load() != 4 {
			content += `,"root_cause":` + root
		}
		content += `}`
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": content}}}})
	}))
	t.Cleanup(fixture.Close)
	p, err := llm.NewProvider(config.LLMConfig{Enabled: true, Provider: "openai", Model: "root-fixture", BaseURL: fixture.URL, Timeout: 3 * time.Second, MaxTokens: 2048}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	// Explicit local-model acceptance reuses the same database and evidence setup.
	if len(providers) > 0 {
		p = providers[0]
	}
	f.history = db.NewLearningStore(f.d.DB)
	f.service = operations.NewEphemeral(operations.Config{Analyzer: triage.NewLLMTriager(p, zerolog.Nop()), Findings: db.NewFindingStore(f.d.DB, zerolog.Nop()), Artifacts: db.NewArtifactStore(f.d.DB, zerolog.Nop()), ArtifactDir: dir, AnalysisHistory: f.history, BatchJobs: db.NewAnalysisJobStore(f.d.DB), Campaigns: db.NewCampaignStore(f.d.DB, zerolog.Nop()), Ledger: operations.NewMemoryLedger()})
	t.Cleanup(func() { _ = f.service.Close(context.Background()) })
	f.s = newTestServer(t, func(c *testServerConfig) {
		c.Operations = f.service
		c.Findings = db.NewFindingStore(f.d.DB, zerolog.Nop())
	})
	return f
}

func (f *rootCauseAcceptance) request(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return triageAPIRequest(t, f.s, method, path, body)
}

// Single analysis retains exact provenance and failures cannot replace a success.
func TestLiveRootCauseRESTAndPersistentHistory(t *testing.T) {
	f := newRootCauseAcceptance(t)
	ctx := context.Background()
	path := "findings/" + f.finding
	old, err := f.service.Finding(ctx, f.finding)
	if err != nil || old.LLMAnalysis == nil || old.LLMAnalysis.RootCause != nil || old.LLMAnalysis.Classification != "legacy retained" {
		t.Fatal("old stored analysis changed", err)
	}
	w := f.request(t, "POST", path+"/analyze", nil)
	var analysis model.LLMAnalysis
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &analysis) != nil || analysis.RootCause == nil || !analysis.RootCause.Advisory || analysis.RootCause.State != "hypothesis" || analysis.RootCause.Category != model.RootCauseDatabaseError || analysis.RootCause.Evidence[0].Marker != "sqlstate" {
		t.Fatal("missing structured REST result", w.Code, w.Body.String())
	}
	runs, err := f.history.ListAnalyses(ctx, f.finding, 50, 0)
	if err != nil || len(runs) != 1 || runs[0].Analysis.RootCause.Summary != analysis.RootCause.Summary || runs[0].EvidenceSchemaVersion != 3 || !strings.HasPrefix(runs[0].PromptVersion, "evidence-v3/") {
		t.Fatal("history lost root cause or provenance", err)
	}
	w = f.request(t, "GET", path+"/analyses/"+runs[0].ID, nil)
	var input model.AnalysisRun
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &input) != nil || strings.Contains(string(input.Input), "PRIVATE_") || !strings.Contains(string(input.Input), "sqlstate") {
		t.Fatal("wrong or private accepted input", w.Code)
	}
	h := sha256.Sum256(input.Input)
	if hex.EncodeToString(h[:]) != input.InputSHA256 {
		t.Fatal("accepted input bytes no longer match their digest")
	}
	// Persistent reads through a new service do not require an enabled model.
	disabled := operations.NewEphemeral(operations.Config{Findings: db.NewFindingStore(f.d.DB, zerolog.Nop()), AnalysisHistory: db.NewLearningStore(f.d.DB)})
	defer func() { _ = disabled.Close(ctx) }()
	retained, err := disabled.Analyses(ctx, f.finding, 50, 0)
	if err != nil || len(retained) != 1 || retained[0].Analysis.RootCause.Category != model.RootCauseDatabaseError || f.calls.Load() != 1 {
		t.Fatal("restart/disabled reads lost analysis", err)
	}
	for _, mode := range []int32{1, 3, 4} {
		f.mode.Store(mode)
		w = f.request(t, "POST", path+"/analyze", nil)
		if w.Code < 500 || strings.Contains(w.Body.String(), "MODEL_PROSE_CANARY") {
			t.Fatal("invalid new result succeeded or leaked provider content", w.Code)
		}
		current, err := f.service.Finding(ctx, f.finding)
		if err != nil || current.LLMAnalysis.RootCause.Summary != analysis.RootCause.Summary {
			t.Fatal("failed attempt replaced previous success", err)
		}
	}
	// Unknown is an explicit new judgment, not absence and not a forced diagnosis.
	f.mode.Store(2)
	w = f.request(t, "POST", path+"/analyze", nil)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &analysis) != nil || analysis.RootCause.State != "insufficient_evidence" || analysis.RootCause.Confidence != 0 || len(analysis.RootCause.Evidence) != 0 {
		t.Fatal("unknown result changed contract", w.Code)
	}
	current, err := f.service.Finding(ctx, f.finding)
	if err != nil || current.Status != model.FindingConfirmed || current.Severity != model.SeverityHigh || current.GroupID != nil || current.Details.FormalEvidence != nil {
		t.Fatal("advisory output changed formal evidence", err)
	}
	runs, err = f.history.ListAnalyses(ctx, f.finding, 50, 0)
	if err != nil || len(runs) != 5 || runs[1].Status != "failed" || runs[2].Status != "failed" || runs[3].Status != "failed" || runs[4].Analysis.RootCause.State != "hypothesis" {
		t.Fatal("attempt history was overwritten", err)
	}
}

// The existing durable batch and MCP action use the same grounded analysis path.
func TestLiveRootCauseBatchAndMCP(t *testing.T) {
	f := newRootCauseAcceptance(t)
	ctx := context.Background()
	accepted := f.request(t, "POST", "campaigns/"+f.campaign+"/analyze", model.AnalysisBatchInput{Mode: "reanalyze", FindingIDs: []string{f.finding}})
	var job model.AnalysisJob
	if accepted.Code != 202 || json.Unmarshal(accepted.Body.Bytes(), &job) != nil {
		t.Fatal("batch not accepted", accepted.Code)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		state, err := f.service.BatchJob(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if state.Terminal() {
			if state.Succeeded != 1 {
				t.Fatal("grounded batch did not succeed", state)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("batch did not finish")
		}
		time.Sleep(5 * time.Millisecond)
	}
	runs, err := f.history.ListAnalyses(ctx, f.finding, 50, 0)
	if err != nil || len(runs) != 1 || runs[0].BatchJobID != job.ID || runs[0].Analysis.RootCause.Category != model.RootCauseDatabaseError {
		t.Fatal("batch lost grounded history", err)
	}
	m := mcpapi.New(f.service)
	left, right := sdk.NewInMemoryTransports()
	ss, err := m.SDK.Connect(ctx, left, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ss.Close() }()
	client, err := sdk.NewClient(&sdk.Implementation{Name: "root-acceptance", Version: "1"}, nil).Connect(ctx, right, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	params := &sdk.CallToolParams{Name: "analyze_finding", Arguments: map[string]any{"finding_id": f.finding, "request_key": "root-cause-mcp"}}
	first, err := client.CallTool(ctx, params)
	if err != nil || first.IsError {
		t.Fatal("MCP action failed", err)
	}
	var receipt struct {
		Data operations.Operation `json:"data"`
	}
	data, _ := json.Marshal(first.StructuredContent)
	if json.Unmarshal(data, &receipt) != nil || receipt.Data.ID == "" {
		t.Fatal("missing action receipt")
	}
	deadline = time.Now().Add(5 * time.Second)
	for {
		r, err := f.service.Operation(ctx, receipt.Data.ID)
		if err != nil {
			t.Fatal(err)
		}
		if r.Status == "COMPLETED" {
			break
		}
		if r.Status == "FAILED" || time.Now().After(deadline) {
			t.Fatal("MCP analysis did not finish", r.Status)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if again, err := client.CallTool(ctx, params); err != nil || again.IsError || f.calls.Load() != 2 {
		t.Fatal("MCP retry repeated the model call", err)
	}
	detail, err := client.CallTool(ctx, &sdk.CallToolParams{Name: "get_finding_detail", Arguments: map[string]any{"finding_id": f.finding}})
	if err != nil || detail.IsError {
		t.Fatal("MCP detail unavailable", err)
	}
	data, _ = json.Marshal(detail.StructuredContent)
	if strings.Contains(string(data), "MODEL_PROSE_CANARY") || strings.Contains(string(data), "ROOT_EXECUTED") || !strings.Contains(string(data), `"category":"database_error"`) || !strings.Contains(string(data), "sqlstate") {
		t.Fatal("MCP lost safe hypothesis or exposed prose", string(data))
	}
	resource, err := client.ReadResource(ctx, &sdk.ReadResourceParams{URI: "ffuuzz://findings/" + f.finding})
	data, _ = json.Marshal(resource)
	if err != nil || strings.Contains(string(data), "MODEL_PROSE_CANARY") {
		t.Fatal("resource exposed root-cause prose", err)
	}
	if f.calls.Load() != 2 {
		t.Fatalf("reading output started more model work: %d", f.calls.Load())
	}
}
