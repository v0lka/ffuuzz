package db

import (
	"context"
	"testing"

	"ffuuzz/internal/endpoint"
	"github.com/google/uuid"
)

// Endpoint discovery must not rewrite traffic referenced by any campaign or finding.
func TestLiveEndpointMergePreservesReferencedRecordings(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	host := uuid.NewString() + ".merge.invalid"
	origin := endpoint.Origin{Scheme: "http", Host: host, Port: 80}
	campaigns := []string{uuid.NewString(), uuid.NewString()}
	for i, id := range campaigns {
		status := "FINISHED"
		if i == 1 {
			status = "RUNNING"
		}
		if _, err := d.DB.ExecContext(ctx, `INSERT INTO campaigns(id,name,status) VALUES($1,'merge fixture',$2)`, id, status); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		for _, id := range campaigns {
			_, _ = d.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, id)
			_, _ = d.DB.Exec(`DELETE FROM campaign_recordings WHERE campaign_id=$1`, id)
			_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, id)
		}
		_, _ = d.DB.Exec(`DELETE FROM recordings WHERE target_host=$1`, host)
	})
	paths := []string{"/seed/one", "/seed/two", "/seed/three", "/seed/four", "/seed/five", "/literal_a", "/literalXa", "/seed/oneMore"}
	ids := make([]string, len(paths))
	for i, path := range paths {
		ids[i] = uuid.NewString()
		if _, err := d.DB.ExecContext(ctx, `INSERT INTO recordings(id,schema_version,created_at,target_scheme,target_host,target_port,target_path,entry_count,kind,source,appendable) VALUES($1,2,now(),'http',$2,80,$3,1,'independent','proxy',TRUE)`, ids[i], host, path); err != nil {
			t.Fatal(err)
		}
		if _, err := d.DB.ExecContext(ctx, `INSERT INTO exchanges(recording_id,request_id,started_at,duration_ms,req_method,req_path,resp_status,seq_order) VALUES($1::uuid,($1::uuid)::text,now(),1,'GET',$2,200,0)`, ids[i], path); err != nil {
			t.Fatal(err)
		}
	}
	for i := range campaigns {
		if _, err := d.DB.ExecContext(ctx, `INSERT INTO campaign_recordings(campaign_id,recording_id) VALUES($1,$2)`, campaigns[i], ids[i]); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO findings(campaign_id,seed_recording_id,type,signature,method,endpoint) VALUES($1,$2,'SERVER_ERROR','merge-fixture','GET','/seed/three')`, campaigns[0], ids[2]); err != nil {
		t.Fatal(err)
	}
	store := d.NewRecordingStore(d.logger)
	merged, err := store.MergeRecordings(ctx, origin, paths[:5], "/seed/{_}")
	if err != nil || merged != 1 {
		t.Fatal("unreferenced inputs did not merge", merged, err)
	}
	for i := range 3 {
		var path string
		if err := d.DB.GetContext(ctx, &path, `SELECT target_path FROM recordings WHERE id=$1 AND entry_count=1`, ids[i]); err != nil || path != paths[i] {
			t.Fatal("referenced input changed", i, path, err)
		}
	}
	// A keeper at the canonical path is protected from appended traffic as well.
	var keeper string
	if err := d.DB.GetContext(ctx, &keeper, `SELECT id FROM recordings WHERE target_host=$1 AND target_path='/seed/{_}' AND entry_count=2`, host); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO campaign_recordings(campaign_id,recording_id) VALUES($1,$2)`, campaigns[0], keeper); err != nil {
		t.Fatal(err)
	}
	merged, err = store.MergeRecordings(ctx, origin, []string{"/literal_a"}, "/seed/{_}")
	if err != nil || merged != 0 {
		t.Fatal("referenced keeper accepted new traffic", merged, err)
	}
	// Literal LIKE characters and segment-prefix lookalikes must stay separate.
	if _, err := store.MergeRecordings(ctx, origin, []string{"/literal_a"}, "/literal/{_}"); err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{6, 7} {
		var path string
		if err := d.DB.GetContext(ctx, &path, `SELECT target_path FROM recordings WHERE id=$1`, ids[i]); err != nil || path != paths[i] {
			t.Fatal("merge included an unrelated path", i, path, err)
		}
	}
}
