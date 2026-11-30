package db

import (
	"context"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Layout maintenance must preserve both historical observations and new writes.
func TestLiveFindingsLayoutPreservesCampaignRunObservations(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	cs, fs := NewCampaignStore(d.DB, zerolog.Nop()), d.NewFindingStore(zerolog.Nop())
	c := model.Campaign{ID: uuid.NewString(), Name: "layout run attribution", Status: model.CampaignCreated,
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := cs.Create(ctx, c); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := d.SetFindingsPartitioning(ctx, false); err != nil {
			t.Errorf("restore findings layout: %v", err)
		}
		for _, query := range []string{"DELETE FROM findings WHERE campaign_id=$1", "DELETE FROM campaigns WHERE id=$1"} {
			if _, err := d.DB.Exec(query, c.ID); err != nil {
				t.Errorf("clean layout run fixture: %v", err)
			}
		}
	})
	run := model.CampaignRun{ID: uuid.NewString(), CampaignID: c.ID, CreatedAt: time.Now().UTC(),
		Seed: 7, ConfigVersion: 1, AlgorithmVersion: model.CampaignRunAlgorithmVersion, RecordingIDs: []string{}}
	if err := cs.BeginRun(ctx, &c, run); err != nil {
		t.Fatal(err)
	}
	if ok, err := cs.UpdateStatus(ctx, c.ID, model.CampaignStarting, model.CampaignRunning); err != nil || !ok {
		t.Fatal(ok, err)
	}
	var ids []string
	for _, partitioned := range []bool{false, true, false, true} {
		if err := d.SetFindingsPartitioning(ctx, partitioned); err != nil {
			t.Fatal(err)
		}
		id := uuid.NewString()
		if err := fs.Create(ctx, model.Finding{ID: id, CampaignID: c.ID, Type: model.FindingServerError,
			Status: model.FindingUnconfirmed, Signature: id, CreatedAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		// Explicit child writes must inherit the same run and observation guards.
		if partitioned {
			var child string
			if err := d.DB.Get(&child, "SELECT tableoid::regclass::text FROM findings WHERE id=$1", id); err != nil {
				t.Fatal(err)
			}
			id = uuid.NewString()
			if _, err := d.DB.Exec("INSERT INTO "+child+"(id,campaign_id,type,signature,method,endpoint) VALUES($1::uuid,$2,'SERVER_ERROR',($1::uuid)::text,'GET','/layout-run')", id, c.ID); err != nil {
				t.Fatal(err)
			}
			ids = append(ids, id)
		}
		for _, id := range ids {
			var observations int
			if err := d.DB.Get(&observations, `SELECT count(*) FROM findings f JOIN finding_occurrences o ON o.finding_id=f.id
 WHERE f.id=$1 AND f.run_id=$2 AND o.run_id=$2 AND o.campaign_id=$3`, id, run.ID, c.ID); err != nil || observations != 1 {
				t.Fatal("run attribution or observation changed", id, observations, err)
			}
		}
		assertBatchQuota(t, d)
	}
}

func TestLiveFindingsPartitionRoundtripPreservesEvidenceAndQuota(t *testing.T) {
	d := performanceDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	ids := []string{uuid.NewString(), uuid.NewString()}
	for _, id := range ids {
		if _, err := d.DB.ExecContext(ctx, `INSERT INTO campaigns(id,name) VALUES($1,'layout acceptance')`, id); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_ = d.SetFindingsPartitioning(context.Background(), false)
		for _, id := range ids {
			_, _ = d.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, id)
			_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, id)
		}
	})
	fid := uuid.NewString()
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO findings(id,campaign_id,type,signature,method,endpoint,details)
 VALUES($1,$2,'SERVER_ERROR','layout','POST','/layout','{"retained":"proof"}');`, fid, ids[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO artifacts(finding_id,file_path,state) VALUES($1,'retained.json','READY')`, fid); err != nil {
		t.Fatal(err)
	}
	var before string
	if err := d.DB.GetContext(ctx, &before, `SELECT row(used_bytes,used_rows)::text FROM storage_budget`); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{true, false, true} {
		if err := d.SetFindingsPartitioning(ctx, enabled); err != nil {
			t.Fatalf("partitioned=%t: %v", enabled, err)
		}
		layout, err := d.FindingsLayout(ctx)
		if err != nil || layout.Partitioned != enabled || enabled && layout.Partitions != 16 {
			t.Fatalf("layout: %+v %v", layout, err)
		}
		var after string
		if err := d.DB.GetContext(ctx, &after, `SELECT row(used_bytes,used_rows)::text FROM storage_budget`); err != nil || after != before {
			t.Fatalf("layout changed logical quota: %s %s %v", before, after, err)
		}
		var intact bool
		if err := d.DB.GetContext(ctx, &intact, `SELECT EXISTS(SELECT 1 FROM findings f JOIN artifacts a ON a.finding_id=f.id WHERE f.id=$1 AND f.details->>'retained'='proof' AND a.file_path='retained.json')`, fid); err != nil || !intact {
			t.Fatal("layout lost finding or artifact", err)
		}
	}
	// Direct child writes must obey the same quota and global identity rules.
	if _, err := d.DB.ExecContext(ctx, `TRUNCATE findings CASCADE`); err == nil {
		t.Fatal("truncate bypassed evidence and quota accounting")
	}
	var child string
	if err := d.DB.GetContext(ctx, &child, `SELECT tableoid::regclass::text FROM findings WHERE id=$1`, fid); err != nil {
		t.Fatal(err)
	}
	var usedRows, usedBytes int64
	if err := d.DB.QueryRowxContext(ctx, `SELECT used_rows,used_bytes FROM storage_budget`).Scan(&usedRows, &usedBytes); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `UPDATE storage_budget SET max_rows=used_rows WHERE id`); err != nil {
		t.Fatal(err)
	}
	defer d.DB.Exec(`UPDATE storage_budget SET max_rows=1000000 WHERE id`) //nolint:errcheck // Dedicated fixture restores its default limit.
	newID := uuid.NewString()
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO `+child+`(id,campaign_id,type,signature,method,endpoint) VALUES($1,$2,'SERVER_ERROR','quota','GET','/quota')`, newID, ids[0]); err == nil {
		t.Fatal("direct partition insert bypassed quota")
	}
	var registryRows int
	if err := d.DB.GetContext(ctx, &registryRows, `SELECT count(*) FROM ffuuzz_finding_keys WHERE id=$1`, newID); err != nil || registryRows != 0 {
		t.Fatal("failed insert left an identity", err)
	}
	if _, err := d.DB.ExecContext(ctx, `UPDATE storage_budget SET max_rows=1000000 WHERE id`); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO `+child+`(id,campaign_id,type,signature,method,endpoint) VALUES($1,$2,'SERVER_ERROR','quota','GET','/quota')`, newID, ids[0]); err != nil {
		t.Fatal(err)
	}
	var afterRows int64
	if err := d.DB.GetContext(ctx, &afterRows, `SELECT used_rows FROM storage_budget`); err != nil || afterRows != usedRows+1 {
		t.Fatal("partition counted a row twice or not at all", afterRows, usedRows, err)
	}
	if _, err := d.DB.ExecContext(ctx, `DELETE FROM findings WHERE id=$1`, newID); err != nil {
		t.Fatal(err)
	}
	var afterBytes int64
	if err := d.DB.QueryRowxContext(ctx, `SELECT used_rows,used_bytes FROM storage_budget`).Scan(&afterRows, &afterBytes); err != nil || usedRows != afterRows || usedBytes != afterBytes {
		t.Fatal("insert/delete changed quota baseline", err)
	}
	// Registry prevents the same ID appearing in two different partitions.
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO findings(id,campaign_id,type,signature,method,endpoint) VALUES($1,$2,'SERVER_ERROR','duplicate','GET','/other')`, fid, ids[1]); err == nil {
		t.Fatal("partitioning lost global finding identity")
	}
	if _, err := d.DB.ExecContext(ctx, `DELETE FROM findings WHERE id=$1`, fid); err != nil {
		t.Fatal(err)
	}
	var remaining int
	if err := d.DB.GetContext(ctx, &remaining, `SELECT (SELECT count(*) FROM artifacts WHERE finding_id=$1)+(SELECT count(*) FROM ffuuzz_finding_keys WHERE id=$1)`, fid); err != nil || remaining != 0 {
		t.Fatal("delete retained orphaned evidence or registry rows", remaining, err)
	}
	// Materialized summaries can be populated after either layout change.
	if err := d.RefreshDashboard(ctx); err != nil {
		t.Fatal(err)
	}
	if err := d.RefreshDashboard(ctx); err != nil {
		t.Fatal("concurrent refresh failed", err)
	}
	summary, err := d.DashboardSummary(ctx)
	if err != nil || summary.Source != "materialized_view" || summary.AsOf.IsZero() {
		t.Fatal("summary freshness unavailable", summary, err)
	}
}

func TestLiveGroupingPendingBeyondFirstTenThousandAndNotifications(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	id := uuid.NewString()
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO campaigns(id,name) VALUES($1,'grouping acceptance')`, id); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, id)
		_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, id)
	})
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO findings(campaign_id,type,status,signature,method,endpoint,group_id)
 SELECT $1,'SERVER_ERROR','CONFIRMED','old-'||n,'GET','/old',gen_random_uuid() FROM generate_series(1,10001) n`, id); err != nil {
		t.Fatal(err)
	}
	fid := uuid.NewString()
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO findings(id,campaign_id,type,status,signature,method,endpoint,severity,details)
 VALUES($1,$2,'SERVER_ERROR','CONFIRMED','new','GET','/new','CRITICAL','{"rule_id":"sample","http_status":500,"mutation_payload":"PRIVATE_DATA"}')`, fid, id); err != nil {
		t.Fatal(err)
	}
	store := d.NewFindingStore(d.logger)
	rows, err := store.ListUngroupedConfirmed(ctx, id, 500)
	if err != nil || len(rows) != 1 || rows[0].ID != fid || rows[0].Details.RuleID != "sample" || rows[0].Details.HTTPStatus != 500 || rows[0].MutationPayload != "" {
		t.Fatal("pending grouping starved or loaded payload", len(rows), err)
	}
	if err := store.UpdateFindingGroups(ctx, map[string]string{fid: uuid.NewString()}); err != nil {
		t.Fatal(err)
	}
	rows, err = store.ListUngroupedConfirmed(ctx, id, 500)
	if err != nil || len(rows) != 0 {
		t.Fatal("assigned row was read again", err)
	}
	notice, err := store.NotificationCounts(ctx, id)
	if err != nil || notice.CriticalCount != 1 || notice.LatestCriticalID != fid {
		t.Fatal("notification metadata is wrong", notice, err)
	}
}

func TestLiveFindingsLayoutRefusesActiveRuntime(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	conn, err := d.DB.Connx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock(7621766629001)`); err != nil {
		t.Fatal(err)
	}
	defer conn.ExecContext(ctx, `SELECT pg_advisory_unlock(7621766629001)`) //nolint:errcheck // Test connection also releases session locks.
	if err := d.SetFindingsPartitioning(ctx, true); err == nil {
		t.Fatal("live runtime permitted offline DDL")
	}
}

// Unknown external dependencies must abort the entire offline transaction.
func TestLiveFindingsLayoutRollsBackWithDependentView(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	if err := d.SetFindingsPartitioning(ctx, false); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `CREATE VIEW ffuuzz_partition_acceptance_dependency AS SELECT id FROM findings`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.DB.Exec(`DROP VIEW IF EXISTS ffuuzz_partition_acceptance_dependency`)
	})
	var before, after string
	if err := d.DB.GetContext(ctx, &before, `SELECT row(used_bytes,used_rows)::text FROM storage_budget`); err != nil {
		t.Fatal(err)
	}
	if err := d.SetFindingsPartitioning(ctx, true); err == nil {
		t.Fatal("layout change removed an unknown dependency")
	}
	layout, err := d.FindingsLayout(ctx)
	if err != nil || layout.Partitioned {
		t.Fatal("failed layout change was not rolled back", layout, err)
	}
	if err := d.DB.GetContext(ctx, &after, `SELECT row(used_bytes,used_rows)::text FROM storage_budget`); err != nil || before != after {
		t.Fatal("rollback changed quota", before, after, err)
	}
	var count int
	if err := d.DB.GetContext(ctx, &count, `SELECT count(*) FROM ffuuzz_partition_acceptance_dependency`); err != nil {
		t.Fatal("rollback lost dependent view", err)
	}
}
