package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"github.com/lib/pq"
)

// Simulate a response lost after the server accepted the request, without reading its receipt.
type lostCreationResponseTransport struct{ base http.RoundTripper }

func (t lostCreationResponseTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := t.base.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	_ = response.Body.Close()
	return nil, errors.New("synthetic lost creation response")
}

func TestLiveBuiltProductCampaignCreationRetries(t *testing.T) {
	dsn, binary := os.Getenv("FFUUZZ_PRODUCT_TEST_DSN"), os.Getenv("FFUUZZ_SMOKE_BINARY")
	if dsn == "" || binary == "" {
		if os.Getenv("FFUUZZ_REQUIRE_PRODUCT_TESTS") == "1" {
			t.Fatal("product acceptance configuration required")
		}
		t.Skip("dedicated PostgreSQL and built binary required")
	}
	if err := validateProductTestDSN(dsn); err != nil || !filepath.IsAbs(binary) {
		t.Fatal("dedicated local database and absolute binary required", err)
	}
	database := productDatabase(t, dsn)
	seedID := uuid.NewString()
	var campaigns, receipts []string
	t.Cleanup(func() {
		for _, cleanup := range []struct {
			query string
			ids   []string
		}{
			{`DELETE FROM operation_requests WHERE id=ANY($1::uuid[])`, receipts},
			{`DELETE FROM campaigns WHERE id=ANY($1::uuid[])`, campaigns},
			{`DELETE FROM recordings WHERE id=ANY($1::uuid[])`, []string{seedID}},
		} {
			if _, err := database.Exec(cleanup.query, pq.Array(cleanup.ids)); err != nil {
				t.Error("clean creation fixture", err)
			}
		}
	})
	dir := t.TempDir()
	p := startProduct(t, binary, dsn, dir)
	seed := model.RecordingSession{ID: seedID, Kind: model.RecordingIndependent, SchemaVersion: 1, CreatedAt: time.Now().UTC(), Target: model.TargetInfo{Scheme: "http", Host: "creation.invalid", Port: 80, Path: "/seed"}, Entries: []model.Exchange{{RequestID: uuid.NewString(), Request: model.RequestData{Method: "GET", Path: "/seed"}, Response: model.ResponseData{Status: 200}}}}
	p.mustRequest(t, http.MethodPost, "/api/v1/recordings/import", map[string]any{"sessions": []model.RecordingSession{seed}}, http.StatusCreated, nil)
	type creation struct {
		path, key string
		body      map[string]any
		receipt   operations.Operation
	}
	cases := []creation{
		{path: "/api/v1/campaigns", key: uuid.NewString(), body: map[string]any{"name": "create-retry-" + uuid.NewString(), "recording_ids": []string{seedID}, "config": model.CampaignConfig{Target: model.TargetURL{BaseURL: "http://creation.invalid"}, Limits: model.CampaignLimits{Workers: 1, RPS: 1, MaxTests: 1, ReqTimeoutMs: 1000}}}},
		{path: "/api/v1/campaigns/quick", key: uuid.NewString(), body: map[string]any{"name": "quick-retry-" + uuid.NewString(), "filter": map[string]any{"scheme": "http", "host": "creation.invalid", "port": 80, "path_prefix": "/seed"}}},
	}
	for i := range cases {
		c := &cases[i]
		data, err := json.Marshal(c.body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequest(http.MethodPost, p.base+c.path, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", c.key)
		lost := &http.Client{Transport: lostCreationResponseTransport{p.client.Transport}, Timeout: 5 * time.Second}
		if _, err := lost.Do(req); err == nil {
			t.Fatal("first response was not lost")
		}
		hash := sha256.Sum256([]byte(c.key))
		if err := database.QueryRow(`SELECT id,resource_id FROM operation_requests WHERE key_hash=$1`, hex.EncodeToString(hash[:])).Scan(&c.receipt.ID, &c.receipt.ResourceID); err != nil {
			t.Fatal("acceptance was not committed", err)
		}
		receipts = append(receipts, c.receipt.ID)
		campaigns = append(campaigns, c.receipt.ResourceID)
		var wait sync.WaitGroup
		for range 8 {
			wait.Go(func() {
				r, err := p.request(context.Background(), http.MethodPost, c.path, c.body, c.key)
				var duplicate operations.Operation
				if err != nil || r.status != http.StatusAccepted || json.Unmarshal(r.body, &duplicate) != nil || duplicate.ID != c.receipt.ID || duplicate.ResourceID != c.receipt.ResourceID {
					t.Errorf("lost-response retry diverged: status=%d error=%v receipt=%+v", r.status, err, duplicate)
				}
			})
		}
		wait.Wait()
		c.receipt = productOperation(t, p, c.receipt.ID)
		if c.receipt.Status != "COMPLETED" {
			t.Fatal("creation failed", c.receipt)
		}
		var count int
		if err := database.QueryRow(`SELECT count(*) FROM campaigns WHERE name=$1`, c.body["name"]).Scan(&count); err != nil || count != 1 {
			t.Fatal("creation was duplicated", count, err)
		}
		changed := map[string]any{}
		for key, value := range c.body {
			changed[key] = value
		}
		changed["name"] = "different-name"
		if conflict, err := p.request(context.Background(), http.MethodPost, c.path, changed, c.key); err != nil || conflict.status != http.StatusConflict {
			t.Fatal("changed body reused key", conflict.status, err)
		}
	}
	// Model a crash after committing the campaign but before recording its terminal receipt.
	if _, err := database.Exec(`UPDATE operation_requests SET status='RUNNING',updated_at=NOW() WHERE id=$1`, cases[1].receipt.ID); err != nil {
		t.Fatal(err)
	}
	p.stop(t)
	p = startProduct(t, binary, dsn, dir)
	for i, c := range cases {
		r, err := p.request(context.Background(), http.MethodPost, c.path, c.body, c.key)
		var original operations.Operation
		if err != nil || r.status != http.StatusAccepted || json.Unmarshal(r.body, &original) != nil || original.ID != c.receipt.ID || original.ResourceID != c.receipt.ResourceID {
			t.Fatal("restart duplicated acceptance", original, err)
		}
		want := "COMPLETED"
		if i == 1 {
			want = "INTERRUPTED"
		}
		if original.Status != want {
			t.Fatal("uncertain creation was automatically repeated", original)
		}
		var count int
		if err := database.QueryRow(`SELECT count(*) FROM campaigns WHERE name=$1`, c.body["name"]).Scan(&count); err != nil || count != 1 {
			t.Fatal("restart duplicated campaign", count, err)
		}
		if _, err := database.Exec(`DELETE FROM campaigns WHERE id=$1`, c.receipt.ResourceID); err != nil {
			t.Fatal(err)
		}
	}
	// Once the original resources disappear, a retry still describes the same historical attempt.
	if _, err := database.Exec(`DELETE FROM recordings WHERE id=$1`, seedID); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		r, err := p.request(context.Background(), http.MethodPost, c.path, c.body, c.key)
		var original operations.Operation
		if err != nil || r.status != http.StatusAccepted || json.Unmarshal(r.body, &original) != nil || original.ID != c.receipt.ID {
			t.Fatal("historical retry revalidated deleted inputs", original, err)
		}
	}
	t.Log("lost responses, concurrent repeats, payload conflicts and restart recovery preserved one campaign per key")
}
