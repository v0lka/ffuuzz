package db

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/endpoint"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

func TestLiveCataloguePagesBoundRowsBytesAndCancellation(t *testing.T) {
	d := performanceDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	host := uuid.NewString() + ".catalogue.test"
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM recordings WHERE target_host=$1`, host) })
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO recordings(id,schema_version,created_at,target_scheme,target_host,target_port,target_path,entry_count)
 SELECT gen_random_uuid(),1,now(),'http',$1,80,'/p-'||lpad(n::text,3,'0'),0 FROM generate_series(0,130) n`, host); err != nil {
		t.Fatal(err)
	}
	// Duplicate scenarios must count as one catalogue path.
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO recordings(id,schema_version,created_at,target_scheme,target_host,target_port,target_path,entry_count)
 VALUES(gen_random_uuid(),1,now(),'http',$1,80,'/p-000',0)`, host); err != nil {
		t.Fatal(err)
	}
	d.DB.SetMaxOpenConns(1)
	s := NewRecordingStore(d.DB, zerolog.Nop())
	o := endpoint.Origin{Scheme: "http", Host: host, Port: 80}
	for _, limit := range []int{1, endpoint.CataloguePageSize} {
		cursor := endpoint.CataloguePath{Origin: o}
		count := 0
		for {
			page, err := s.ReadCataloguePage(ctx, &cursor, limit)
			if err != nil || len(page.Paths) > limit {
				t.Fatal("unbounded page", page, err)
			}
			finished := false
			for _, path := range page.Paths {
				if path.Origin != o {
					finished = true
					break
				}
				if path.Path != fmt.Sprintf("/p-%03d", count) || path.Oversized {
					t.Fatal("distinct path skipped or repeated", count, path)
				}
				count++
				cursor = path
			}
			if d.DB.Stats().InUse != 0 {
				t.Fatal("page retained a connection")
			}
			if finished || !page.More {
				break
			}
		}
		if count != 131 {
			t.Fatal("keyset missed a path", limit, count)
		}
	}
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO recordings(id,schema_version,created_at,target_scheme,target_host,target_port,target_path,entry_count)
 VALUES(gen_random_uuid(),1,now(),'http',$1,80,$2,0)`, host, "/zz-"+strings.Repeat("é", endpoint.CataloguePathBytes/2)); err != nil {
		t.Fatal(err)
	}
	cursor := endpoint.CataloguePath{Origin: o, Path: "/p-130"}
	page, err := s.ReadCataloguePage(ctx, &cursor, 1)
	if err != nil || len(page.Paths) != 1 || !page.Paths[0].Oversized || page.Paths[0].Path != "" {
		t.Fatal("SQL transferred an oversized UTF-8 path", page, err)
	}
	conn, err := d.DB.Connx(ctx)
	if err != nil {
		t.Fatal(err)
	}
	blocked, stop := context.WithTimeout(ctx, 10*time.Millisecond)
	_, readErr := s.ReadCataloguePage(blocked, nil, 1)
	stop()
	_ = conn.Close()
	if !errors.Is(readErr, context.DeadlineExceeded) {
		t.Fatal("pool wait ignored cancellation", readErr)
	}
	if _, err := s.ReadCataloguePage(ctx, nil, 1); err != nil {
		t.Fatal("canceled read retained the only connection", err)
	}
}

// Limit the integration fixture to its own origin without changing production SQL.
type scopedCatalogueStore struct {
	*RecordingStore
	origin   endpoint.Origin
	readDone bool
	pages    int
	merges   int
}

func (s *scopedCatalogueStore) ReadCataloguePage(ctx context.Context, after *endpoint.CataloguePath, limit int) (endpoint.CataloguePage, error) {
	if after == nil {
		after = &endpoint.CataloguePath{Origin: s.origin}
	}
	page, err := s.RecordingStore.ReadCataloguePage(ctx, after, min(limit, 7))
	if err != nil {
		return page, err
	}
	s.pages++
	for i, path := range page.Paths {
		if path.Origin != s.origin {
			page.Paths = page.Paths[:i]
			page.More = false
			break
		}
	}
	s.readDone = !page.More
	return page, nil
}

func (s *scopedCatalogueStore) MergeRecordings(ctx context.Context, origin endpoint.Origin, sources []string, target string) (int, error) {
	if !s.readDone {
		return 0, errors.New("merge changed an unfinished catalogue scan")
	}
	s.merges++
	return s.RecordingStore.MergeRecordings(ctx, origin, sources, target)
}

func TestLiveCatalogueRebuildPreservesCorpusReferencesAndRepeats(t *testing.T) {
	d := performanceDatabase(t)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	host, campaign := uuid.NewString()+".rebuild.test", uuid.NewString()
	t.Cleanup(func() {
		_, _ = d.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, campaign)
		_, _ = d.DB.Exec(`DELETE FROM campaign_recordings WHERE campaign_id=$1`, campaign)
		_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, campaign)
		_, _ = d.DB.Exec(`DELETE FROM recordings WHERE target_host=$1`, host)
	})
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO recordings(id,schema_version,created_at,target_scheme,target_host,target_port,target_path,entry_count,kind,source,appendable)
 SELECT gen_random_uuid(),1,now(),'http',$1,80,'/api/'||branch||'/word-'||lpad(n::text,3,'0'),1,'independent','proxy',TRUE
 FROM unnest(ARRAY['alpha','beta']) branch CROSS JOIN generate_series(0,129) n`, host); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO campaigns(id,name,status) VALUES($1,'catalogue fixture','FINISHED')`, campaign); err != nil {
		t.Fatal(err)
	}
	var protectedAlpha, protectedBeta string
	if err := d.DB.GetContext(ctx, &protectedAlpha, `SELECT id FROM recordings WHERE target_host=$1 AND target_path='/api/alpha/word-000'`, host); err != nil {
		t.Fatal(err)
	}
	if err := d.DB.GetContext(ctx, &protectedBeta, `SELECT id FROM recordings WHERE target_host=$1 AND target_path='/api/beta/word-000'`, host); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO campaign_recordings(campaign_id,recording_id) VALUES($1,$2)`, campaign, protectedAlpha); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO findings(campaign_id,seed_recording_id,type,signature,method,endpoint) VALUES($1,$2,'SERVER_ERROR','catalogue-fixture','GET','/api/beta/word-000')`, campaign, protectedBeta); err != nil {
		t.Fatal(err)
	}
	scenario := uuid.NewString()
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO recordings(id,schema_version,created_at,target_scheme,target_host,target_port,target_path,entry_count,kind,source,appendable)
 VALUES($1,1,now(),'http',$2,80,'/api/alpha/word-000',1,'scenario','json',FALSE)`, scenario, host); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO exchanges(recording_id,request_id,started_at,duration_ms,req_method,req_path,req_query,resp_status,seq_order)
 SELECT id,id::text,now(),1,'GET','/wire%2F'||target_path,'x=1',200,0 FROM recordings WHERE target_host=$1`, host); err != nil {
		t.Fatal(err)
	}
	fingerprint := func() string {
		var sum string
		if err := d.DB.GetContext(ctx, &sum, `SELECT md5(string_agg(e.request_id||':'||e.req_path||'?'||e.req_query,',' ORDER BY e.request_id))
 FROM exchanges e JOIN recordings r ON r.id=e.recording_id WHERE r.target_host=$1`, host); err != nil {
			t.Fatal(err)
		}
		return sum
	}
	before := fingerprint()
	d.DB.SetMaxOpenConns(1)
	store := &scopedCatalogueStore{RecordingStore: NewRecordingStore(d.DB, zerolog.Nop()), origin: endpoint.Origin{Scheme: "http", Host: host, Port: 80}}
	r := endpoint.NewResolver(store, zerolog.Nop())
	defer func() { _ = r.Close(context.Background()) }()
	if err := r.RebuildFromDB(ctx); err != nil || store.pages < 2 || store.merges != 2 {
		t.Fatal("incomplete paginated rebuild", err, store.pages, store.merges)
	}
	if fingerprint() != before {
		t.Fatal("startup merge changed captured wire traffic")
	}
	var rows, entries int
	if err := d.DB.QueryRowxContext(ctx, `SELECT count(*),sum(entry_count) FROM recordings WHERE target_host=$1`, host).Scan(&rows, &entries); err != nil || rows != 5 || entries != 261 {
		t.Fatal("startup merge lost corpus entries", rows, entries, err)
	}
	for _, protected := range []struct{ id, path string }{{protectedAlpha, "/api/alpha/word-000"}, {protectedBeta, "/api/beta/word-000"}, {scenario, "/api/alpha/word-000"}} {
		var path string
		if err := d.DB.GetContext(ctx, &path, `SELECT target_path FROM recordings WHERE id=$1 AND entry_count=1`, protected.id); err != nil || path != protected.path {
			t.Fatal("startup merge changed protected traffic", path, err)
		}
	}
	store.readDone, store.pages, store.merges = false, 0, 0
	if err := r.RebuildFromDB(ctx); err != nil || store.merges != 0 || fingerprint() != before {
		t.Fatal("repeated rebuild was not idempotent", err, store.merges)
	}
	if d.DB.Stats().InUse != 0 {
		t.Fatal("rebuild retained a cursor or transaction")
	}
}
