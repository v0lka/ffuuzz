package db

import (
	"context"
	"github.com/google/uuid"
	"testing"
)

// The acceptance harness admits only a disposable local database. Reapply the
// new migration there to exercise an upgrade with a preexisting latest result.
func TestLiveLearningMigrationPreservesLegacyResult(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	cid, fid := uuid.NewString(), uuid.NewString()
	if _, err := d.DB.Exec(`INSERT INTO campaigns(id,name) VALUES($1,'legacy analysis migration')`, cid); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, cid)
		_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, cid)
	})
	if _, err := d.DB.Exec(`INSERT INTO findings(id,campaign_id,type,signature,method,endpoint,llm_analysis) VALUES($1,$2,'SERVER_ERROR','legacy','GET','/legacy','{"classification":"retained","severity":"LOW","model_used":"ollama/legacy"}'::jsonb)`, fid, cid); err != nil {
		t.Fatal(err)
	}
	down, err := migrationsFS.ReadFile("migrations/022_learning_history.down.sql")
	if err != nil {
		t.Fatal(err)
	}
	up, err := migrationsFS.ReadFile("migrations/022_learning_history.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(string(down)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(string(up)); err != nil {
		t.Fatal(err)
	}
	runs, err := NewLearningStore(d.DB).ListAnalyses(ctx, fid, 50, 0)
	if err != nil || len(runs) != 1 || runs[0].ID == "" || runs[0].Analysis == nil || runs[0].Analysis.Classification != "retained" || runs[0].ModelUsed != "ollama/legacy" || runs[0].PromptVersion != "legacy/unknown" || runs[0].InputSHA256 != "" {
		t.Fatal("migration invented provenance or lost legacy output", runs, err)
	}
	var used, actual int64
	if err := d.DB.Get(&used, `SELECT used_bytes FROM storage_budget WHERE id`); err != nil {
		t.Fatal(err)
	}
	// The two newly tracked tables must account for their payloads; a
	// down/up roundtrip should return exactly to the same logical usage.
	if _, err := d.DB.Exec(string(down)); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(string(up)); err != nil {
		t.Fatal(err)
	}
	if err := d.DB.Get(&actual, `SELECT used_bytes FROM storage_budget WHERE id`); err != nil || actual != used {
		t.Fatal("migration quota drift", used, actual, err)
	}
}
