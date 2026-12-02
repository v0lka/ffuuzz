package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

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

// The real provider adapter talks only to a local fixture, never to a paid model.
type reportAcceptance struct {
	d                 *db.Database
	s                 *Server
	service           *operations.Service
	generator         operations.ReportGenerator
	store             *db.LLMReportStore
	campaign, finding string
	calls             atomic.Int32
	mode              atomic.Int32
	entered           chan struct{}
	release           chan struct{}
	canceled          chan struct{}
}

func newReportAcceptance(t *testing.T, providers ...triage.LLMProvider) *reportAcceptance {
	t.Helper()
	f := &reportAcceptance{d: triageAcceptanceDB(t), campaign: uuid.NewString(), finding: uuid.NewString(), entered: make(chan struct{}, 8), release: make(chan struct{}), canceled: make(chan struct{}, 8)}
	if _, err := f.d.DB.Exec(`INSERT INTO campaigns(id,name,config) VALUES($1,'PRIVATE_CAMPAIGN','{"target":{"authorization":"PRIVATE_CONFIG"}}')`, f.campaign); err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.DB.Exec(`INSERT INTO findings(id,campaign_id,type,signature,method,endpoint,severity,details,mutation_payload) VALUES($1,$2,'HEADER_CHANGE','report-fixture','GET','https://USER:PRIVATE_PASSWORD@example.test/PRIVATE_ROUTE/42?key=PRIVATE_QUERY#PRIVATE_FRAGMENT','HIGH','{"observed_header_value":"PRIVATE_HEADER","reflection_context":"PRIVATE_BODY"}','PRIVATE_MUTATION')`, f.finding, f.campaign); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		data, err := io.ReadAll(io.LimitReader(r.Body, 128<<10))
		if err != nil || strings.Contains(string(data), "PRIVATE_") || !strings.Contains(string(data), "finding_order") || !strings.Contains(string(data), f.finding) {
			t.Error("unsafe or incomplete report prompt")
		}
		select {
		case f.entered <- struct{}{}:
		default:
		}
		switch f.mode.Load() {
		case 1:
			select {
			case <-f.release:
			case <-r.Context().Done():
				select {
				case f.canceled <- struct{}{}:
				default:
				}
				return
			}
		case 2:
			w.WriteHeader(500)
			_, _ = w.Write([]byte(`{"error":"PRIVATE_PROVIDER_ERROR"}`))
			return
		}
		content := `{"finding_order":["` + f.finding + `"],"next_steps":[]}`
		if f.mode.Load() == 3 {
			content = strings.Repeat("x", (32<<10)+1)
		}
		if f.mode.Load() == 4 {
			content = "invalid\x00report"
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"finish_reason": "stop", "message": map[string]any{"role": "assistant", "content": content}}}})
	}))
	t.Cleanup(server.Close)
	p, err := llm.NewProvider(config.LLMConfig{Enabled: true, Provider: "openai", Model: "fixture-report", BaseURL: server.URL, Timeout: 5 * time.Second, MaxTokens: 4096}, zerolog.Nop())
	if err != nil {
		t.Fatal(err)
	}
	// Explicit local-model acceptance reuses the same durable report lifecycle.
	if len(providers) > 0 {
		p = providers[0]
	}
	f.generator = p
	f.store = db.NewLLMReportStore(f.d.DB)
	cs := db.NewCampaignStore(f.d.DB, zerolog.Nop())
	f.service = operations.NewEphemeral(operations.Config{Campaigns: cs, Reports: cs, LLMReports: f.store, ReportGenerator: p})
	t.Cleanup(func() { _ = f.service.Close(context.Background()) })
	f.s = newTestServer(t, func(c *testServerConfig) { c.Operations = f.service })
	return f
}

func (f *reportAcceptance) request(t *testing.T, method, path, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	f.s.router.ServeHTTP(w, r)
	if strings.Contains(w.Body.String(), "PRIVATE_") {
		t.Fatal("private report data escaped REST")
	}
	return w
}

func decodeReport(t *testing.T, w *httptest.ResponseRecorder, status int) model.LLMReport {
	t.Helper()
	if w.Code != status {
		t.Fatalf("unexpected report response: %d %s", w.Code, w.Body.String())
	}
	var r model.LLMReport
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil || r.ID == "" || !r.Advisory {
		t.Fatal("invalid report response", err)
	}
	if strings.Contains(w.Body.String(), "input_json") || strings.Contains(w.Body.String(), "key_hash") {
		t.Fatal("private provenance exposed")
	}
	return r
}

func (f *reportAcceptance) await(t *testing.T, id string) model.LLMReport {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		r := decodeReport(t, f.request(t, "GET", "llm-reports/"+id, "", ""), 200)
		if r.Status != "queued" && r.Status != "running" {
			return r
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("report did not finish")
	return model.LLMReport{}
}

// REST, PostgreSQL and the actual SDK share one generation and immutable snapshot.
func TestLiveLLMReportRESTPersistenceAndMCP(t *testing.T) {
	f := newReportAcceptance(t)
	f.mode.Store(1)
	path := "campaigns/" + f.campaign + "/llm-reports"
	r := decodeReport(t, f.request(t, "POST", path, "report-one", "{}"), 202)
	select {
	case <-f.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("provider not called")
	}
	again := decodeReport(t, f.request(t, "POST", path, "report-one", "{}"), 202)
	if r.ID != again.ID || f.calls.Load() != 1 {
		t.Fatal("retry duplicated generation")
	}
	if w := f.request(t, "POST", path, "report-one", fmt.Sprintf(`{"finding_ids":[%q]}`, f.finding)); w.Code != 409 {
		t.Fatal("changed arguments reused key")
	}
	if _, err := f.d.DB.Exec(`UPDATE findings SET severity='LOW',endpoint='/PRIVATE_CHANGED' WHERE id=$1`, f.finding); err != nil {
		t.Fatal(err)
	}
	close(f.release)
	result := f.await(t, r.ID)
	if result.Status != "succeeded" || !strings.Contains(result.Content, f.finding) || result.ModelUsed != "openai/fixture-report" || result.OutcomeUnknown || result.FinishedAt == nil {
		t.Fatal("report result incomplete", result.Status)
	}
	persisted, err := f.store.GetLLMReport(context.Background(), r.ID)
	if err != nil || fmt.Sprintf("%x", sha256.Sum256(persisted.Input)) != result.InputSHA256 || !strings.Contains(string(persisted.Input), "HIGH") || strings.Contains(string(persisted.Input), "PRIVATE_") {
		t.Fatal("input snapshot/digest changed", err)
	}
	w := f.request(t, "GET", path, "", "")
	var history []model.LLMReport
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &history) != nil || len(history) != 1 || history[0].Content != "" || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("history leaked prose or lost metadata")
	}
	// Reads and idempotent retrieval keep working after LLM is disabled.
	disabled := operations.NewEphemeral(operations.Config{LLMReports: f.store})
	defer func() { _ = disabled.Close(context.Background()) }()
	old, err := disabled.StartLLMReport(context.Background(), f.campaign, "report-one", model.LLMReportInput{})
	if err != nil || old.ID != r.ID || old.Content != result.Content || f.calls.Load() != 1 {
		t.Fatal("disabled provider lost history/retry", err)
	}
	decodeReport(t, f.request(t, "POST", "llm-reports/"+r.ID+"/cancel", "", ""), 200)
	if f.await(t, r.ID).Status != "succeeded" {
		t.Fatal("late cancel overwrote success")
	}
	f.mode.Store(0)
	// A real SDK client preserves report text longer than generic preview clipping.
	m := mcpapi.New(f.service)
	left, right := sdk.NewInMemoryTransports()
	ss, err := m.SDK.Connect(context.Background(), left, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ss.Close() }()
	client, err := sdk.NewClient(&sdk.Implementation{Name: "report-acceptance", Version: "1"}, nil).Connect(context.Background(), right, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = client.Close() }()
	accepted, err := client.CallTool(context.Background(), &sdk.CallToolParams{Name: "generate_report", Arguments: map[string]any{"campaign_id": f.campaign, "request_key": "mcp-report-one"}})
	if err != nil || accepted.IsError {
		t.Fatal("MCP report not accepted", err)
	}
	data, _ := json.Marshal(accepted.StructuredContent)
	var envelope struct {
		Data model.LLMReport `json:"data"`
	}
	if json.Unmarshal(data, &envelope) != nil || envelope.Data.ID == "" {
		t.Fatal("missing MCP report identity")
	}
	f.await(t, envelope.Data.ID)
	detail, err := client.CallTool(context.Background(), &sdk.CallToolParams{Name: "get_llm_report", Arguments: map[string]any{"report_id": envelope.Data.ID}})
	if err != nil || detail.IsError {
		t.Fatal("MCP result missing", err)
	}
	data, _ = json.Marshal(detail.StructuredContent)
	if json.Unmarshal(data, &envelope) != nil || !strings.Contains(envelope.Data.Content, f.finding) {
		t.Fatal("MCP silently clipped generated text")
	}
	// The ordinary local export retains its documented human labels and routes.
	w = httptest.NewRecorder()
	f.s.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/campaigns/"+f.campaign+"/report?format=json", nil))
	if w.Code != 200 || f.calls.Load() != 2 {
		t.Fatal("ordinary export called model")
	}
}

// Cancellation accepted by another service cancels the underlying provider call.
func TestLiveLLMReportRemoteCancelAndPrivateErrors(t *testing.T) {
	f := newReportAcceptance(t)
	f.mode.Store(1)
	path := "campaigns/" + f.campaign + "/llm-reports"
	r := decodeReport(t, f.request(t, "POST", path, "report-cancel", "{}"), 202)
	select {
	case <-f.entered:
	case <-time.After(3 * time.Second):
		t.Fatal("provider not called")
	}
	remote := operations.NewEphemeral(operations.Config{LLMReports: db.NewLLMReportStore(f.d.DB)})
	defer func() { _ = remote.Close(context.Background()) }()
	stop, err := remote.CancelLLMReport(context.Background(), r.ID)
	if err != nil || stop.Status != "cancelled" || !stop.OutcomeUnknown {
		t.Fatal("remote cancel not persisted", err)
	}
	select {
	case <-f.canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("remote cancel did not reach provider")
	}
	if err = f.service.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if result := f.await(t, r.ID); result.Status != "cancelled" || result.Content != "" {
		t.Fatal("late completion undid cancellation")
	}
	// Restart with the same store; failures never reveal provider response text.
	cs := db.NewCampaignStore(f.d.DB, zerolog.Nop())
	f.service = operations.NewEphemeral(operations.Config{Campaigns: cs, Reports: cs, LLMReports: f.store, ReportGenerator: f.generator})
	f.s = newTestServer(t, func(c *testServerConfig) { c.Operations = f.service })
	for _, mode := range []int32{2, 3, 4} {
		f.mode.Store(mode)
		r := decodeReport(t, f.request(t, "POST", path, fmt.Sprintf("report-fail-%d", mode), "{}"), 202)
		result := f.await(t, r.ID)
		code := "LLM_REPORT_FAILED"
		if mode == 2 {
			code = "LLM_UNAVAILABLE"
		}
		if result.Status != "failed" || result.ErrorCode != code || result.Content != "" {
			t.Fatal("invalid provider result persisted", result.Status, result.ErrorCode)
		}
	}
	before := f.calls.Load()
	for _, tc := range []struct {
		key, body string
		status    int
	}{
		{"", `{}`, 400}, {"bad", `{}`, 400}, {"unknown-field", `{"prompt":"PRIVATE_INPUT"}`, 400},
		{"null-body", `null`, 400}, {"array-body", `[]`, 400}, {"trailing-body", `{} {}`, 400},
		{"foreign-finding", fmt.Sprintf(`{"finding_ids":[%q]}`, uuid.NewString()), 422},
		{"duplicate-id", fmt.Sprintf(`{"finding_ids":[%q,%q]}`, f.finding, f.finding), 422},
	} {
		if w := f.request(t, "POST", path, tc.key, tc.body); w.Code != tc.status {
			t.Fatal("invalid selection accepted", tc.key, w.Code)
		}
	}
	if before != f.calls.Load() {
		t.Fatal("invalid arguments reached provider")
	}
}

// A bounded explicit selection works even when a full export exceeds 5000 rows.
func TestLiveLLMReportSelectsFromLargeCampaign(t *testing.T) {
	f := newReportAcceptance(t)
	if _, err := f.d.DB.Exec(`INSERT INTO findings(id,campaign_id,type,signature,method,endpoint) SELECT gen_random_uuid(),$1,'SERVER_ERROR','large-report-'||n,'GET','/large' FROM generate_series(1,5000)n`, f.campaign); err != nil {
		t.Fatal(err)
	}
	path := "campaigns/" + f.campaign + "/llm-reports"
	if w := f.request(t, "POST", path, "large-all", "{}"); w.Code != 422 || f.calls.Load() != 0 {
		t.Fatal("oversized all-selection reached provider", w.Code)
	}
	r := decodeReport(t, f.request(t, "POST", path, "large-subset", fmt.Sprintf(`{"finding_ids":[%q]}`, f.finding)), 202)
	if result := f.await(t, r.ID); result.Status != "succeeded" || result.Selected != 1 || f.calls.Load() != 1 {
		t.Fatal("bounded subset failed", result.Status)
	}
}
