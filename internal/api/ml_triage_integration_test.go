package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/db"
	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/ml"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"github.com/jmoiron/sqlx"
	"github.com/rs/zerolog"
)

// A pinned local substitute verifies projection and lifecycle, not model quality.
type triageFixtureEmbeddings struct {
	fail          bool
	calls         int
	maxInputBytes int
	failure       error
}

func (p *triageFixtureEmbeddings) Identity(ctx context.Context) (model.EmbeddingIdentity, error) {
	return model.EmbeddingIdentity{Model: "fixture-model", Digest: strings.Repeat("a", 64), Dimension: 32}, nil
}
func (p *triageFixtureEmbeddings) Embed(ctx context.Context, texts []string) ([][]float64, error) {
	p.calls++
	if p.fail {
		if p.failure != nil {
			return nil, p.failure
		}
		return nil, errors.New("PRIVATE_PROVIDER_ERROR")
	}
	for _, text := range texts {
		p.maxInputBytes = max(p.maxInputBytes, len(text))
		if strings.Contains(text, "PRIVATE_") {
			return nil, errors.New("private evidence reached provider")
		}
	}
	vectors := make([][]float64, len(texts))
	for i, text := range texts {
		v := make([]float64, 32)
		v[0] = 1
		if strings.Contains(text, `"candidate_status":200`) {
			v[0], v[1] = 0, 1
		}
		vectors[i] = v
	}
	return vectors, nil
}

// A new PostgreSQL schema isolates API acceptance from migration and quota tests.
func triageAcceptanceDB(t *testing.T) *db.Database {
	t.Helper()
	dsn := os.Getenv("FFUUZZ_FIX_TEST_DSN")
	if dsn == "" {
		if os.Getenv("FFUUZZ_REQUIRE_DB_TESTS") == "1" {
			t.Fatal("dedicated acceptance DB required")
		}
		t.Skip("dedicated local acceptance DB required")
	}
	u, err := url.Parse(dsn)
	if err != nil || u.Hostname() != "127.0.0.1" || u.Path != "/ffuuzz_fixes_acceptance" {
		t.Fatal("dedicated local acceptance DB required")
	}
	admin, err := sqlx.Connect("postgres", dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := "ml_api_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = admin.Exec("CREATE SCHEMA " + schema); err != nil {
		t.Fatal(err)
	}
	q := u.Query()
	q.Set("search_path", schema)
	u.RawQuery = q.Encode()
	d, err := db.Open(u.String(), zerolog.Nop())
	if err != nil {
		_, _ = admin.Exec("DROP SCHEMA " + schema + " CASCADE")
		_ = admin.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = d.Close(); _, _ = admin.Exec("DROP SCHEMA " + schema + " CASCADE"); _ = admin.Close() })
	return d
}

func triageAPIRequest(t *testing.T, s *Server, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	data := ""
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		data = string(b)
	}
	r := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(data))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	s.router.ServeHTTP(w, r)
	return w
}

// Manual review, train, predict, restart and feedback all use real stores and REST.
func TestLiveMLTriageReviewTrainPredictAndRestart(t *testing.T) {
	testMLTriageReviewTrainPredictAndRestart(t)
}

func testMLTriageReviewTrainPredictAndRestart(t *testing.T) {
	t.Helper()
	d := triageAcceptanceDB(t)
	ctx := context.Background()
	cid := uuid.NewString()
	root := t.TempDir()
	if _, err := d.DB.Exec(`INSERT INTO campaigns(id,name)VALUES($1,'ML acceptance synthetic labels')`, cid); err != nil {
		t.Fatal(err)
	}
	p := &triageFixtureEmbeddings{}
	epsilon := .1
	store := db.NewMLTriageStore(d.DB)
	newServer := func() (*Server, *operations.Service) {
		ops := operations.NewEphemeral(operations.Config{Campaigns: db.NewCampaignStore(d.DB, zerolog.Nop()), Findings: db.NewFindingStore(d.DB, zerolog.Nop()), Artifacts: db.NewArtifactStore(d.DB, zerolog.Nop()), Learning: db.NewLearningStore(d.DB), MLTriage: store, ArtifactDir: root, EmbeddingsEnabled: true, Embeddings: p})
		s := newTestServer(t, func(c *testServerConfig) { c.Operations = ops })
		t.Cleanup(func() { _ = s.Shutdown(ctx); _ = ops.Close(ctx) })
		return s, ops
	}
	s, ops := newServer()
	base := "campaigns/" + cid + "/ml-triage/"
	w := triageAPIRequest(t, s, "POST", base+"models", map[string]any{})
	var insufficient model.MLTriageModelRecord
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &insufficient) != nil || insufficient.Summary.Classifier.State != "insufficient_data" || insufficient.Summary.Ranker.State != "insufficient_data" {
		t.Fatal(w.Code, w.Body.String())
	}
	ids := []string{}
	revisions := map[string]int{}
	splitGroups := map[string]int{}
	// Find independent normalized paths in each deterministic group split.
	for group := 0; splitGroups["train"] < 16 || splitGroups["validation"] < 4 || splitGroups["test"] < 4; group++ {
		path := fmt.Sprintf("/route-%c%c%c", 'a'+rune(group/676%26), 'a'+rune(group/26%26), 'a'+rune(group%26))
		h := sha256.Sum256([]byte("ffuuzz-dataset-group/v1\n" + endpoint.NormalizePath(path)))
		n, _ := strconv.ParseUint(hex.EncodeToString(h[:4]), 16, 32)
		split := "train"
		if n%100 >= 90 {
			split = "test"
		} else if n%100 >= 80 {
			split = "validation"
		}
		maximum := 4
		if split == "train" {
			maximum = 16
		}
		if splitGroups[split] >= maximum {
			continue
		}
		splitGroups[split]++
		for sample := 0; sample < 4; sample++ {
			id := uuid.NewString()
			ids = append(ids, id)
			status, priority, label := 500, 3, "true_positive"
			if sample%2 == 0 {
				status, priority, label = 200, 0, "false_positive"
			}
			if _, err := d.DB.Exec(`INSERT INTO findings(id,campaign_id,type,status,severity,signature,method,endpoint,details)VALUES($1::uuid,$2,'SERVER_ERROR','UNCONFIRMED','INFO',($1::uuid)::text,'POST',$3,'{}')`, id, cid, path); err != nil {
				t.Fatal(err)
			}
			requestBody, responseBody := `{"password":"PRIVATE_BODY"}`, `{"message":"PRIVATE_RESPONSE"}`

			payload := model.ArtifactPayload{FindingID: id, CampaignID: cid, Session: model.RecordingSession{Entries: []model.Exchange{{DurationMs: int64(status), Request: model.RequestData{Method: "POST", Path: path, Headers: map[string][]string{"Authorization": {"PRIVATE_SECRET"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(requestBody))}, Response: model.ResponseData{Status: status, Headers: map[string][]string{"Content-Type": {"application/json"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(responseBody))}}}}}
			data, err := json.Marshal(payload)
			if err != nil {
				t.Fatal(err)
			}
			name := id + ".json"
			if err = os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
				t.Fatal(err)
			}
			if _, err = d.DB.Exec(`INSERT INTO artifacts(finding_id,file_path,state,size_bytes,sha256)VALUES($1,$2,'READY',$3,$4)`, id, name, len(data), artifactio.Digest(data)); err != nil {
				t.Fatal(err)
			}
			w = triageAPIRequest(t, s, "POST", "findings/"+id+"/reviews", map[string]any{"label": label, "reviewer": "synthetic-reviewer", "reason": "PRIVATE_NOTE", "priority": priority, "expected_revision": 0})
			if w.Code != 201 {
				t.Fatal(w.Code, w.Body.String())
			}
			revisions[id] = 1
		}
	}
	w = triageAPIRequest(t, s, "POST", base+"models", map[string]any{})
	var trained model.MLTriageModelRecord
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &trained) != nil || trained.Summary.Classifier.State != "ready" || trained.Summary.Ranker.State != "ready" {
		t.Fatal(w.Code, w.Body.String())
	}
	for _, key := range []string{`"encoder":`, `"forest":`, `"rank_weights":`, "PRIVATE_"} {
		if strings.Contains(w.Body.String(), key) {
			t.Fatal("private training output", key)
		}
	}
	w = triageAPIRequest(t, s, "POST", base+"models", map[string]any{})
	var duplicate model.MLTriageModelRecord
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &duplicate) != nil || duplicate.ID != trained.ID {
		t.Fatal("duplicate model receipt", w.Code, w.Body.String())
	}
	w = triageAPIRequest(t, s, "POST", base+"runs", model.MLTriageRunInput{ModelID: trained.ID, FindingIDs: ids, Cluster: &model.MLTriageClusterConfig{Epsilon: epsilon, MinSamples: 2}})
	var run model.MLTriageRun
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &run) != nil || run.Scored != 96 || run.ClusteringState != "ready" || run.Clustering == nil || run.Clustering.Clusters != 2 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = triageAPIRequest(t, s, "GET", "ml-triage/runs/"+run.ID+"/items?limit=50", nil)
	var first []model.MLTriageRunItem
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &first) != nil || len(first) != 50 {
		t.Fatal(w.Code, w.Body.String())
	}
	for i, item := range first {
		if item.Rank == nil || *item.Rank != i+1 || item.Prediction == nil || item.Prediction.Ranker.PriorityScore == nil {
			t.Fatal(item)
		}
	}
	w = triageAPIRequest(t, s, "GET", "ml-triage/runs/"+run.ID+"/items?limit=50&offset=50", nil)
	var second []model.MLTriageRunItem
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &second) != nil || len(second) != 46 {
		t.Fatal(w.Code, w.Body.String())
	}
	if *first[len(first)-1].Prediction.Ranker.PriorityScore < *second[0].Prediction.Ranker.PriorityScore {
		t.Fatal("ranking resets across pages")
	}
	trainingMembers := 0
	for _, item := range append(first, second...) {
		if item.TrainingMember {
			trainingMembers++
		}
	}
	if trainingMembers != 64 {
		t.Fatal("held-out samples marked as training members", trainingMembers)
	}
	var unchanged int
	if err := d.DB.Get(&unchanged, `SELECT count(*) FROM findings WHERE campaign_id=$1 AND status='UNCONFIRMED' AND severity='INFO' AND group_id IS NULL AND llm_analysis IS NULL`, cid); err != nil || unchanged != 96 {
		t.Fatal("formal findings changed", unchanged, err)
	}
	if err := ops.Close(ctx); err != nil {
		t.Fatal(err)
	}
	s, _ = newServer()
	w = triageAPIRequest(t, s, "GET", "ml-triage/models/"+trained.ID, nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), trained.ModelDigest) {
		t.Fatal("restart lost model", w.Code, w.Body.String())
	}
	w = triageAPIRequest(t, s, "POST", base+"runs", model.MLTriageRunInput{ModelID: trained.ID, FindingIDs: ids, Cluster: &model.MLTriageClusterConfig{Epsilon: epsilon, MinSamples: 2}})
	var replayed model.MLTriageRun
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &replayed) != nil || replayed.ID != run.ID {
		t.Fatal("repeated run duplicated snapshot", w.Code, w.Body.String())
	}
	// Updated and removed human labels affect the next model, never the old one.
	w = triageAPIRequest(t, s, "POST", "findings/"+ids[0]+"/reviews", map[string]any{"label": "true_positive", "reviewer": "synthetic-reviewer", "priority": 2, "expected_revision": revisions[ids[0]]})
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = triageAPIRequest(t, s, "POST", "findings/"+ids[1]+"/reviews", map[string]any{"label": "unknown", "reviewer": "synthetic-reviewer", "expected_revision": revisions[ids[1]]})
	if w.Code != 201 {
		t.Fatal(w.Code, w.Body.String())
	}
	w = triageAPIRequest(t, s, "POST", base+"models", map[string]any{})
	var retrained model.MLTriageModelRecord
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &retrained) != nil || retrained.ID == trained.ID || retrained.Summary.DatasetSHA256 == trained.Summary.DatasetSHA256 || retrained.Summary.Samples.InputExamples != 95 {
		t.Fatal(w.Code, w.Body.String())
	}
	// Offline provider failure is explicit and keeps local classifier/ranker advice.
	p.fail = true
	w = triageAPIRequest(t, s, "POST", base+"runs", model.MLTriageRunInput{ModelID: retrained.ID, FindingIDs: ids[:4], Cluster: &model.MLTriageClusterConfig{Epsilon: .1, MinSamples: 2}})
	var offline model.MLTriageRun
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &offline) != nil || offline.Scored != 4 || offline.ClusteringState != "unavailable" || strings.Contains(w.Body.String(), "PRIVATE_") {
		t.Fatal(w.Code, w.Body.String())
	}
	// A context refusal retains advice and reports a distinct, safe public reason.
	p.failure = &ml.ProviderError{Code: "EMBEDDING_CONTEXT_LIMIT"}
	w = triageAPIRequest(t, s, "POST", base+"runs", model.MLTriageRunInput{ModelID: retrained.ID, FindingIDs: ids[:4], Cluster: &model.MLTriageClusterConfig{Epsilon: .1, MinSamples: 2}})
	var contextLimited model.MLTriageRun
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &contextLimited) != nil || contextLimited.Scored != 4 || contextLimited.ClusteringState != "unavailable" || contextLimited.ClusteringReason != "EMBEDDING_CONTEXT_LIMIT" || contextLimited.Clustering != nil {
		t.Fatal("context refusal lost advice or fabricated clusters", w.Code, w.Body.String())
	}
	// Tampering with snapshot membership cannot enter inference after restart.
	if _, err := d.DB.Exec(`UPDATE ml_triage_models SET samples_json='[]' WHERE id=$1`, retrained.ID); err != nil {
		t.Fatal(err)
	}
	w = triageAPIRequest(t, s, "POST", base+"runs", model.MLTriageRunInput{ModelID: retrained.ID, FindingIDs: ids[:1]})
	if w.Code != 422 || !strings.Contains(w.Body.String(), "INVALID_MODEL") {
		t.Fatal(w.Code, w.Body.String())
	}
	// A malformed private model cannot enter inference after restart.
	if _, err := d.DB.Exec(`UPDATE ml_triage_models SET model_json='{}' WHERE id=$1`, trained.ID); err != nil {
		t.Fatal(err)
	}
	w = triageAPIRequest(t, s, "POST", base+"runs", model.MLTriageRunInput{ModelID: trained.ID, FindingIDs: ids[:1]})
	if w.Code != 422 || !strings.Contains(w.Body.String(), "INVALID_MODEL") {
		t.Fatal(w.Code, w.Body.String())
	}
}
