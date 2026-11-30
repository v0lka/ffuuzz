package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
	"github.com/rs/zerolog"
)

// Dedicated local fixtures keep campaign reports independent of other live tests.
func campaignReportFixture(t *testing.T, count int) (*Database, string) {
	t.Helper()
	d := performanceDatabase(t)
	id := uuid.NewString()
	_, err := d.DB.Exec(`INSERT INTO campaigns(id,name,status,tests_done,findings_total,config)
 VALUES($1,'report acceptance','RUNNING',123,7,'{"target":{"authorization":"PRIVATE_CONFIG"}}')`, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = d.DB.Exec(`DELETE FROM findings WHERE campaign_id=$1`, id)
		_, _ = d.DB.Exec(`DELETE FROM campaigns WHERE id=$1`, id)
	})
	_, err = d.DB.Exec(`INSERT INTO findings(id,campaign_id,type,status,signature,method,endpoint,created_at,severity,details,mutation_payload)
 SELECT gen_random_uuid(),$1,'SERVER_ERROR','UNCONFIRMED','report-'||n,'POST',
 'https://USER:PRIVATE_PASSWORD@example.test/items?key=PRIVATE_QUERY#PRIVATE_FRAGMENT',
 '2026-10-16T12:00:00Z'::timestamptz,'HIGH','{"match_snippet":"PRIVATE_BODY"}','PRIVATE_MUTATION'
 FROM generate_series(1,$2) n`, id, count)
	if err != nil {
		t.Fatal(err)
	}
	return d, id
}

func TestLiveCampaignReportCompleteAndRedacted(t *testing.T) {
	d, id := campaignReportFixture(t, 137)
	ctx := context.Background()
	store := NewCampaignStore(d.DB, zerolog.Nop())
	var findingID string
	if err := d.DB.Get(&findingID, `SELECT id FROM findings WHERE campaign_id=$1 ORDER BY id LIMIT 1`, id); err != nil {
		t.Fatal(err)
	}
	// A newer failed receipt must win over a ready artifact, even at timestamp ties.
	_, err := d.DB.Exec(`INSERT INTO artifacts(id,finding_id,file_path,created_at,state) VALUES
 ('11111111-1111-4111-8111-111111111111',$1,'/PRIVATE_PATH/old.json','2026-10-16T13:00:00Z','READY'),
 ('eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee',$1,'/PRIVATE_PATH/new.json','2026-10-16T13:00:00Z','FAILED')`, findingID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`UPDATE findings SET reproduce_runs=NULL WHERE id=$1`, findingID); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.CampaignReportSnapshot(ctx, id)
	if err != nil || len(snapshot.Findings) != 137 || snapshot.Findings[0].EvidenceState != "FAILED" || snapshot.Findings[0].ReproduceRuns != 0 {
		t.Fatalf("snapshot: %v %+v", err, snapshot)
	}
	for i := 1; i < len(snapshot.Findings); i++ {
		if snapshot.Findings[i-1].ID >= snapshot.Findings[i].ID {
			t.Fatal("unstable timestamp tie ordering")
		}
	}
	service := operations.NewEphemeral(operations.Config{Reports: store})
	defer func() { _ = service.Close(ctx) }()
	for _, format := range []string{"json", "html", "markdown", "csv"} {
		out, err := service.CampaignReport(ctx, operations.CampaignReportInput{CampaignID: id, Options: findingreport.CampaignOptions{Format: format}})
		if err != nil {
			t.Fatal(format, err)
		}
		if strings.Contains(out.Content, "PRIVATE_") || strings.Contains(out.Content, "USER:") || out.NextOffset != nil {
			t.Fatal("report leaked omitted fields or paginated")
		}
		if format == "json" {
			var report findingreport.CampaignDocument
			if err := json.Unmarshal([]byte(out.Content), &report); err != nil || report.Summary.Total != 137 || len(*report.Findings) != 137 || report.Summary.ByEvidence["FAILED"] != 1 || report.Campaign.FindingsTotal != 7 || !report.Interim {
				t.Fatalf("invalid complete report: %v", err)
			}
		}
	}
	if missing, err := store.CampaignReportSnapshot(ctx, uuid.NewString()); err != nil || missing != nil {
		t.Fatal("missing report behavior changed")
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.CampaignReportSnapshot(cancelled, id); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation ignored: %v", err)
	}
}

func TestLiveCampaignReportSnapshotSurvivesConcurrentPublication(t *testing.T) {
	d, id := campaignReportFixture(t, 3)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if _, err := d.DB.ExecContext(ctx, `UPDATE campaigns SET findings_total=3 WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	var fid string
	if err := d.DB.GetContext(ctx, &fid, `SELECT id FROM findings WHERE campaign_id=$1 ORDER BY id LIMIT 1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.ExecContext(ctx, `INSERT INTO artifacts(finding_id,file_path,state) VALUES($1,'old.json','READY')`, fid); err != nil {
		t.Fatal(err)
	}
	writer, err := d.DB.BeginTxx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback() //nolint:errcheck // Test cleanup also handles early failure.
	if _, err := writer.ExecContext(ctx, `LOCK TABLE artifacts IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}
	type result struct {
		snapshot *model.CampaignReportSnapshot
		err      error
	}
	done := make(chan result, 1)
	store := NewCampaignStore(d.DB, zerolog.Nop())
	go func() { s, err := store.CampaignReportSnapshot(ctx, id); done <- result{s, err} }()
	// A relation lock pauses the second read after the campaign snapshot was taken.
	for {
		var waiting bool
		err := d.DB.GetContext(ctx, &waiting, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity
 WHERE datname=current_database() AND wait_event_type='Lock'
 AND query LIKE '%FROM findings f LEFT JOIN LATERAL%')`)
		if err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("snapshot did not reach barrier")
		case <-time.After(5 * time.Millisecond):
		}
	}
	if _, err := writer.ExecContext(ctx, `UPDATE campaigns SET findings_total=4 WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.ExecContext(ctx, `UPDATE findings SET status='CONFIRMED' WHERE campaign_id=$1`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.ExecContext(ctx, `INSERT INTO findings(campaign_id,type,signature,method,endpoint) VALUES($1,'TIMEOUT','new','GET','/new')`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.ExecContext(ctx, `INSERT INTO artifacts(finding_id,file_path,state,created_at) VALUES($1,'new.json','PENDING',now()+interval '1 second')`, fid); err != nil {
		t.Fatal(err)
	}
	if err := writer.Commit(); err != nil {
		t.Fatal(err)
	}
	r := <-done
	if r.err != nil || len(r.snapshot.Findings) != 3 || r.snapshot.Campaign.FindingsTotal != 3 || r.snapshot.Findings[0].EvidenceState != "READY" {
		t.Fatalf("mixed snapshot: %v %+v", r.err, r.snapshot)
	}
	for _, f := range r.snapshot.Findings {
		if f.Status != "UNCONFIRMED" {
			t.Fatal("finding state crossed snapshot boundary")
		}
	}
	next, err := store.CampaignReportSnapshot(ctx, id)
	if err != nil || len(next.Findings) != 4 || next.Campaign.FindingsTotal != 4 {
		t.Fatalf("subsequent snapshot missed publications: %v", err)
	}
	found := false
	for _, f := range next.Findings {
		if f.ID == fid {
			found = f.EvidenceState == "PENDING"
		}
	}
	if !found {
		t.Fatal("latest publication state lost")
	}
}

func TestLiveCampaignReportCountAndByteBudgets(t *testing.T) {
	d, id := campaignReportFixture(t, model.MaxReportFindings+1)
	store := NewCampaignStore(d.DB, zerolog.Nop())
	ctx := context.Background()
	if out, err := store.CampaignReportSnapshot(ctx, id); !errors.Is(err, model.ErrReportLimit) || out != nil {
		t.Fatalf("count budget ignored: %v", err)
	}
	// Keep the count within budget and exceed bytes with individually bounded paths.
	if _, err := d.DB.Exec(`DELETE FROM findings WHERE id IN (SELECT id FROM findings WHERE campaign_id=$1 ORDER BY id LIMIT 1001)`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := d.DB.Exec(`UPDATE findings SET endpoint=$2 WHERE campaign_id=$1`, id, strings.Repeat("x", 2048)); err != nil {
		t.Fatal(err)
	}
	if out, err := store.CampaignReportSnapshot(ctx, id); !errors.Is(err, model.ErrReportLimit) || out != nil {
		t.Fatalf("byte budget ignored: %v", err)
	}
	// Failure rolls the read transaction back and leaves storage available.
	if err := d.DB.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestLiveCampaignReportOversizedEndpointsStayRedacted(t *testing.T) {
	cases := []struct {
		name, endpoint string
		oversized      bool
	}{
		{"long_userinfo", "https://" + strings.Repeat("PRIVATE_PASSWORD", 300) + "@example.test/path", true},
		{"long_query", "https://example.test/path?token=" + strings.Repeat("PRIVATE_QUERY", 300), true},
		{"long_path", "/" + strings.Repeat("x", 2048), true},
		{"long_unicode", "/" + strings.Repeat("雪", 2048), true},
		{"exact_limit", "/" + strings.Repeat("x", 2047), false},
		{"unicode_at_limit", "/" + strings.Repeat("雪", 2047), false},
		{"short_url", "https://user:PRIVATE_PASSWORD@example.test/path?token=PRIVATE_QUERY", false},
	}
	d, id := campaignReportFixture(t, len(cases))
	ctx := context.Background()
	var ids []string
	if err := d.DB.SelectContext(ctx, &ids, `SELECT id FROM findings WHERE campaign_id=$1 ORDER BY id`, id); err != nil {
		t.Fatal(err)
	}
	for i, tc := range cases {
		if _, err := d.DB.ExecContext(ctx, `UPDATE findings SET endpoint=$2 WHERE id=$1`, ids[i], tc.endpoint); err != nil {
			t.Fatal(err)
		}
	}
	store := NewCampaignStore(d.DB, zerolog.Nop())
	for _, selected := range []bool{false, true} {
		var snapshot *model.CampaignReportSnapshot
		var err error
		if selected {
			snapshot, err = store.LLMReportSnapshot(ctx, id, ids)
		} else {
			snapshot, err = store.CampaignReportSnapshot(ctx, id)
		}
		if err != nil || snapshot == nil || len(snapshot.Findings) != len(cases) {
			t.Fatalf("selected=%t: invalid snapshot: %v", selected, err)
		}
		byID := make(map[string]model.CampaignReportFinding, len(snapshot.Findings))
		for _, f := range snapshot.Findings {
			byID[f.ID] = f
		}
		for i, tc := range cases {
			f := byID[ids[i]]
			want := tc.endpoint
			if tc.oversized {
				want = "[redacted endpoint]"
			}
			if f.Endpoint != want || f.MetadataTruncated != tc.oversized {
				t.Fatalf("%s selected=%t: unsafe projection or incorrect truncation flag", tc.name, selected)
			}
		}
	}
	service := operations.NewEphemeral(operations.Config{Reports: store})
	t.Cleanup(func() { _ = service.Close(ctx) })
	for _, format := range []string{"json", "html", "markdown", "csv"} {
		out, err := service.CampaignReport(ctx, operations.CampaignReportInput{CampaignID: id, Options: findingreport.CampaignOptions{Format: format}})
		if err != nil || out == nil || !out.Redacted || strings.Contains(out.Content, "PRIVATE_") || !strings.Contains(out.Content, "[redacted endpoint]") {
			t.Fatalf("%s lost the redacted endpoint boundary: %v", format, err)
		}
	}
}
