package db

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// The production service works without an analyzer or runner, including restart.
func TestLiveResponseClusteringPersistenceQuotaAndRestart(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	cid := uuid.NewString()
	root := t.TempDir()
	if _, err := d.DB.Exec(`INSERT INTO campaigns(id,name) VALUES($1,'local body templates')`, cid); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.DB.Exec(`UPDATE storage_budget SET max_bytes=1073741824,max_rows=1000000 WHERE id`)
		_, _ = d.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, cid)
		_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, cid)
	})
	ids := []string{}
	for _, body := range []string{`{"message":"product catalog available PRIVATE_ALPHA"}`, `{"message":"product catalog available PRIVATE_ALPHA"}`, `{"message":"database query failed PRIVATE_BETA"}`, `{"message":"database query failed PRIVATE_BETA"}`} {
		id := uuid.NewString()
		ids = append(ids, id)
		if _, err := d.DB.Exec(`INSERT INTO findings(id,campaign_id,type,signature,method,endpoint) VALUES($1::uuid,$2,'SERVER_ERROR',($1::uuid)::text,'GET','/same')`, id, cid); err != nil {
			t.Fatal(err)
		}
		p := model.ArtifactPayload{FindingID: id, CampaignID: cid, Session: model.RecordingSession{Entries: []model.Exchange{{Response: model.ResponseData{Status: 500, BodyB64: base64.StdEncoding.EncodeToString([]byte(body))}}}}}
		b, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		name := id + ".json"
		if err := os.WriteFile(filepath.Join(root, name), b, 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := d.DB.Exec(`INSERT INTO artifacts(finding_id,file_path,state,size_bytes,sha256) VALUES($1,$2,'READY',$3,$4)`, id, name, len(b), artifactio.Digest(b)); err != nil {
			t.Fatal(err)
		}
	}
	store := NewResponseClusterStore(d.DB)
	newService := func() *operations.Service {
		return operations.NewEphemeral(operations.Config{Campaigns: NewCampaignStore(d.DB, zerolog.Nop()), Findings: NewFindingStore(d.DB, zerolog.Nop()), Artifacts: NewArtifactStore(d.DB, zerolog.Nop()), ArtifactDir: root, ResponseClusters: store})
	}
	s := newService()
	defer func() { _ = s.Close(ctx) }()
	r, err := s.ClusterResponses(ctx, cid, model.ResponseClusterInput{FindingIDs: ids, Clusters: 2})
	if err != nil || r.Status != "completed" || r.Clustered != 4 {
		t.Fatal(r, err)
	}
	assertBatchQuota(t, d)
	var raw string
	if err := d.DB.Get(&raw, `SELECT data::text FROM response_cluster_runs WHERE id=$1`, r.ID); err != nil {
		t.Fatal(err)
	}
	for _, word := range []string{"PRIVATE_", "product", "database", "body_b64", "vocabulary\":"} {
		if strings.Contains(raw, word) {
			t.Fatal("raw term retained", word)
		}
	}
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	s = newService()
	got, err := s.ResponseCluster(ctx, r.ID)
	if err != nil || !reflect.DeepEqual(*got, *r) {
		t.Fatal(got, err)
	}
	page, err := s.ResponseClusterItems(ctx, r.ID, 2, 0)
	if err != nil || len(page) != 2 {
		t.Fatal(page, err)
	}
	page2, err := s.ResponseClusterItems(ctx, r.ID, 2, 2)
	if err != nil || len(page2) != 2 || page[0].FindingID >= page2[0].FindingID {
		t.Fatal(page, page2, err)
	}
	var before int
	if err := d.DB.Get(&before, `SELECT count(*) FROM response_cluster_runs WHERE campaign_id=$1`, cid); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=used_bytes,max_rows=used_rows WHERE id`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ClusterResponses(ctx, cid, model.ResponseClusterInput{}); operations.PublicError(err).Code != "STORAGE_LIMIT" {
		t.Fatal(err)
	}
	var after int
	if err := d.DB.Get(&after, `SELECT count(*) FROM response_cluster_runs WHERE campaign_id=$1`, cid); err != nil || before != after {
		t.Fatal("partial snapshot", before, after, err)
	}
	assertBatchQuota(t, d)
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=1073741824,max_rows=1000000 WHERE id`); err != nil {
		t.Fatal(err)
	}
	// Stored assignments do not mutate the formal finding or create human labels.
	var untouched int
	if err := d.DB.Get(&untouched, `SELECT count(*) FROM findings WHERE campaign_id=$1 AND status='UNCONFIRMED' AND severity='' AND llm_analysis IS NULL`, cid); err != nil {
		t.Fatal(err)
	}
	if untouched != 4 {
		t.Fatal("formal metadata changed", untouched)
	}
	if _, err := d.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, cid); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, cid); err != nil {
		t.Fatal(err)
	}
	assertBatchQuota(t, d)
	if got, err := store.GetResponseCluster(ctx, r.ID); err != nil || got != nil {
		t.Fatal("cascade", got, err)
	}
}

func TestLiveResponseClusterMigrationRoundtripAndAssociation(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	cid := uuid.NewString()
	if _, err := d.DB.Exec(`INSERT INTO campaigns(id,name) VALUES($1,'cluster migration')`, cid); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, cid) })
	s := NewResponseClusterStore(d.DB)
	r := model.ResponseClusterRun{ID: uuid.NewString(), CampaignID: cid, Selected: 1, Excluded: 1}
	if err := s.SaveResponseClusters(ctx, r, []model.ResponseClusterItem{{FindingID: uuid.NewString(), State: "missing"}}); err == nil {
		t.Fatal("foreign selection persisted")
	}
	r.Selected = 0
	r.Excluded = 0
	if err := s.SaveResponseClusters(ctx, r, []model.ResponseClusterItem{}); err != nil {
		t.Fatal(err)
	}
	assertBatchQuota(t, d)
	for _, name := range []string{"024_response_clustering.down.sql", "024_response_clustering.up.sql"} {
		b, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.DB.Exec(string(b)); err != nil {
			t.Fatal(err)
		}
		assertBatchQuota(t, d)
	}
}
