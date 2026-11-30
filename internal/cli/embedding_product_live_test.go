package cli

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/localmodel"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

func TestLiveBuiltProductMLDetectors(t *testing.T) {
	weights, archive := os.Getenv("FFUUZZ_TEST_EMBEDDING_GGUF"), os.Getenv("FFUUZZ_TEST_LLAMA_ARCHIVE")
	dsn, binary := os.Getenv("FFUUZZ_PRODUCT_TEST_DSN"), os.Getenv("FFUUZZ_SMOKE_BINARY")
	if weights == "" || archive == "" || dsn == "" || binary == "" {
		t.Skip("explicit reviewed weights, runtime, built product and dedicated PostgreSQL required")
	}
	if err := validateProductTestDSN(dsn); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(t.TempDir(), "private-model-cache")
	if err := os.Mkdir(cache, 0700); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "llama-"+localmodel.RuntimeVersion+".tar.gz"), data, 0600); err != nil {
		t.Fatal(err)
	}
	product := startProduct(t, binary, dsn, t.TempDir(), "FFUUZZ_LOCAL_MODEL_DIR="+cache)
	const modelPath = "/api/v1/local-model"
	const purpose = "?purpose=embeddings"
	var status localmodel.Status
	product.mustRequest(t, http.MethodPost, modelPath+"/prepare"+purpose,
		localmodel.SetupRequest{ModelID: localmodel.EmbeddingModelID, ExistingPath: weights}, http.StatusAccepted, nil)
	deadline := time.Now().Add(30 * time.Second)
	for time.Now().Before(deadline) {
		product.mustRequest(t, http.MethodGet, modelPath+purpose, nil, http.StatusOK, &status)
		if status.State == "stopped" || status.State == "error" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if status.State != "stopped" || !status.ModelAvailable {
		t.Fatal("embedding asset did not prepare", status)
	}
	var caps model.MLCapabilities
	product.mustRequest(t, http.MethodGet, "/api/v1/ml/capabilities", nil, http.StatusOK, &caps)
	product.mustRequest(t, http.MethodGet, modelPath+purpose, nil, http.StatusOK, &status)
	if caps.Paused || !caps.IsolationForest.Available || !caps.Embeddings.Available || status.State != "stopped" {
		t.Fatal("availability must not start the engine", caps, status)
	}

	// Mutating the only query value returns a diagnostic with the same HTTP status.
	var control atomic.Uint64
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		if r.URL.Query().Get("id") != "normal" {
			_, _ = io.WriteString(w, "<h1>Database transaction failed</h1><p>PostgreSQL connection error. Stack trace: pool exhausted.</p>")
			return
		}
		extra := strings.Repeat(" ", int(control.Add(1)%11))
		_, _ = io.WriteString(w, "<h1>Product catalog</h1><p>Travel backpack available for delivery. Price $39.</p>"+extra)
	}))
	defer target.Close()
	seedID := uuid.NewString()
	seed := model.RecordingSession{ID: seedID, Kind: model.RecordingIndependent, SchemaVersion: 1, CreatedAt: time.Now().UTC(),
		Target: model.TargetInfo{Scheme: "http", Host: "fixture.invalid", Port: 80, Path: "/products"},
		Entries: []model.Exchange{{RequestID: uuid.NewString(), StartedAt: time.Now().UTC(),
			Request: model.RequestData{Method: "GET", Path: "/products", Query: "id=normal"}, Response: model.ResponseData{Status: 200}}}}
	product.mustRequest(t, http.MethodPost, "/api/v1/recordings/import", map[string]any{"sessions": []model.RecordingSession{seed}}, http.StatusCreated, nil)
	config := model.CampaignConfig{Target: model.TargetURL{BaseURL: target.URL},
		Limits:    model.CampaignLimits{Workers: 1, RPS: 100, MaxTests: 1, ReqTimeoutMs: 1000},
		Mutations: model.MutationConfig{Params: true, Param: []string{"remove"}, Intensity: 1},
		ML: model.MLConfig{IsolationForest: model.IsolationConfig{Enabled: true, TrainingSamples: 32},
			Embeddings: model.EmbeddingDetectorConfig{Enabled: true}, MaxControlRequests: 64}}
	campaign := product.mustCreateCampaign(t, map[string]any{"name": "Detector acceptance", "recording_ids": []string{seedID}, "config": config})
	receipt, err := product.command(context.Background(), campaign.ID, "start", uuid.NewString())
	if err != nil {
		t.Fatal(err)
	}
	if done := productOperation(t, product, receipt.ID); done.Status != "COMPLETED" {
		t.Fatal(done)
	}
	productCampaign(t, product, campaign.ID, model.CampaignFinished)
	var stats model.CampaignStats
	prefix := "/api/v1/campaigns/" + campaign.ID
	product.mustRequest(t, http.MethodGet, prefix+"/stats", nil, http.StatusOK, &stats)
	if stats.Execution.ML == nil || stats.Execution.ML.IsolationForest.Evaluated != 1 || stats.Execution.ML.Embeddings.Evaluated != 1 {
		t.Fatalf("both detectors must evaluate a response: %+v", stats.Execution)
	}
	var findings []model.Finding
	product.mustRequest(t, http.MethodGet, prefix+"/findings", nil, http.StatusOK, &findings)
	findingID := ""
	for _, finding := range findings {
		if finding.Type == model.FindingEmbedding && finding.Severity == model.SeverityInfo {
			findingID = finding.ID
		}
	}
	if findingID == "" {
		t.Fatal("expected an informational embedding finding", findings)
	}
	findingPath := "/api/v1/findings/" + findingID
	product.mustRequest(t, http.MethodPost, findingPath+"/reproduce", map[string]any{"runs": 1}, http.StatusAccepted, nil)
	deadline = time.Now().Add(30 * time.Second)
	var reproduced model.Finding
	for time.Now().Before(deadline) {
		product.mustRequest(t, http.MethodGet, findingPath, nil, http.StatusOK, &reproduced)
		if reproduced.ReproduceStatus != string(model.ReproduceEnqueued) && reproduced.ReproduceStatus != string(model.ReproduceRunning) {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if reproduced.ReproduceStatus != string(model.ReproduceConfirmed) || reproduced.Severity != model.SeverityInfo {
		t.Fatal("the repeated embedding signal must stay informational", reproduced.ReproduceStatus, reproduced.Severity)
	}
	product.mustRequest(t, http.MethodPost, prefix+"/ml-triage/models", map[string]any{}, http.StatusConflict, nil)
	product.mustRequest(t, http.MethodPost, modelPath+"/unload"+purpose, nil, http.StatusOK, &status)
	if status.State != "stopped" {
		t.Fatal(status)
	}
	t.Log("Isolation Forest evaluated, Qwen published an informational finding, and training remained paused")
}
