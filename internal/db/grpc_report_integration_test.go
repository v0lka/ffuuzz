package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
)

// Fixtures live only in the explicitly configured disposable local database.
func nativeReportFixture(t *testing.T, count int) (*Database, *GRPCHistoryStore, string) {
	t.Helper()
	d := performanceDatabase(t)
	store := NewGRPCHistoryStore(d.DB)
	id, schema := uuid.NewString(), uuid.NewString()
	created := time.Now().UTC()
	campaign := model.GRPCCampaign{ID: id, SchemaID: schema, Method: "/example.Service/Call", Status: "RUNNING", CreatedAt: created, UpdatedAt: created, Tests: count, Findings: count, CallsIssued: 12, MaxRPCs: 100, Stats: model.GRPCReplayStats{Attempts: 12, MessagesSent: 24}, ErrorCode: "PRIVATE_ERROR"}
	data, err := json.Marshal(campaign)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Save(context.Background(), model.GRPCObject{ID: id, Kind: "campaign", Status: "RUNNING", CreatedAt: created, Data: data}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM grpc_objects WHERE id=$1 OR parent_id=$1`, id) })
	_, err = d.DB.Exec(`INSERT INTO grpc_objects(id,kind,parent_id,status,created_at,data)
 SELECT gen_random_uuid(),'finding',$1,'CONFIRMED',$3,jsonb_build_object(
 'id','PRIVATE_UNTRUSTED_JSON_ID','campaign_id','PRIVATE_PARENT','schema_id',$2::text,
 'method','/example.Service/Call','criterion',jsonb_build_object('kind','GRPC_STATUS_CHANGE','status_code',13,'metadata_key','PRIVATE_KEY','value_digest','PRIVATE_DIGEST'),
 'operator','field_removal','field','name','confirmed',true,'runs',3,'matched',3,
 'reproduced',false,'reproduction_calls',9,'reproduction_stats',jsonb_build_object('attempts',9,'messages_sent',18,'private','PRIVATE_STATS'),
 'control',jsonb_build_object('metadata','PRIVATE_AUTH','target_url','PRIVATE_TARGET'),
 'candidate',jsonb_build_object('payload_b64',repeat('PRIVATE_PAYLOAD',1000)),
 'evidence',jsonb_build_object('status_message','PRIVATE_MESSAGE','requests',repeat('PRIVATE_WIRE',1000)),
 'evidence_truncated',true,'private_extra','PRIVATE_EXTRA') FROM generate_series(1,$4)`, id, schema, created, count)
	if err != nil {
		t.Fatal(err)
	}
	return d, store, id
}

func TestLiveNativeReportCompletePrivateProjectionAndFormats(t *testing.T) {
	d, store, id := nativeReportFixture(t, 125)
	ctx := context.Background()
	snapshot, err := store.GRPCCampaignReportSnapshot(ctx, id)
	if err != nil || snapshot == nil || len(snapshot.Findings) != 125 || snapshot.AsOf.IsZero() {
		t.Fatal("native snapshot incomplete", err)
	}
	// Check the storage boundary itself, before the operations sanitizer runs.
	data, err := json.Marshal(snapshot)
	if err != nil || strings.Contains(string(data), "PRIVATE_") {
		t.Fatal("private data crossed report storage boundary", err)
	}
	for i, f := range snapshot.Findings {
		if f.CampaignID != id || f.Reproduced == nil || *f.Reproduced || f.ReproductionCalls != 9 || !f.EvidenceStored || !f.EvidenceTruncated {
			t.Fatal("native projection lost provenance", f)
		}
		if i > 0 && snapshot.Findings[i-1].ID >= f.ID {
			t.Fatal("unstable finding order")
		}
	}
	s := operations.NewEphemeral(operations.Config{GRPCReports: store})
	defer func() { _ = s.Close(ctx) }()
	for _, format := range []string{"json", "html", "markdown", "csv", "pdf"} {
		out, err := s.CampaignReport(ctx, operations.CampaignReportInput{CampaignID: id, Protocol: "grpc", Options: findingreport.CampaignOptions{Format: format}})
		if err != nil || out == nil || strings.Contains(out.Content, "PRIVATE_") || out.NextOffset != nil {
			t.Fatal("native complete export failed", format, err)
		}
		if format == "json" {
			var report findingreport.GRPCCampaignDocument
			if err := json.Unmarshal([]byte(out.Content), &report); err != nil || report.Summary.Total != 125 || len(*report.Findings) != 125 || report.Summary.ByReproduction["NOT_REPRODUCED"] != 125 || !report.Interim {
				t.Fatal("native report semantics lost", err)
			}
		}
	}
	// Read operations do not alter campaign counters or reproduction receipts.
	var calls int
	if err := d.DB.Get(&calls, `SELECT (data->>'calls_issued')::int FROM grpc_objects WHERE id=$1`, id); err != nil || calls != 12 {
		t.Fatal("report changed campaign", err)
	}
	missing, err := store.GRPCCampaignReportSnapshot(ctx, uuid.NewString())
	if err != nil || missing != nil {
		t.Fatal("missing native report", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.GRPCCampaignReportSnapshot(cancelled, id); !errors.Is(err, context.Canceled) {
		t.Fatal("native report ignored cancellation", err)
	}
}

func TestLiveNativeReportSnapshotConcurrentPublication(t *testing.T) {
	d, store, id := nativeReportFixture(t, 1)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if _, err := d.DB.ExecContext(ctx, `UPDATE grpc_objects SET data=jsonb_set(data,'{tests}','9') WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		// Every committed version publishes both counters atomically.
		for value := 10; value < 60; value++ {
			tx, err := d.DB.BeginTxx(ctx, nil)
			if err != nil {
				done <- err
				return
			}
			for _, query := range []string{
				`UPDATE grpc_objects SET data=jsonb_set(data,'{tests}',to_jsonb($2::int)) WHERE id=$1`,
				`UPDATE grpc_objects SET data=jsonb_set(data,'{reproduction_calls}',to_jsonb($2::int)) WHERE parent_id=$1`,
			} {
				if _, err = tx.ExecContext(ctx, query, id, value); err != nil {
					_ = tx.Rollback()
					done <- err
					return
				}
			}
			if err := tx.Commit(); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	var problem error
	for range 60 {
		snapshot, err := store.GRPCCampaignReportSnapshot(ctx, id)
		if err != nil {
			problem = err
			break
		}
		if snapshot.Campaign.Tests != snapshot.Findings[0].ReproductionCalls {
			problem = fmt.Errorf("mixed native snapshot: tests=%d reproduction_calls=%d", snapshot.Campaign.Tests, snapshot.Findings[0].ReproductionCalls)
			break
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if problem != nil {
		t.Fatal(problem)
	}
}

func TestLiveNativeReportRejectsOversizedCampaign(t *testing.T) {
	_, store, id := nativeReportFixture(t, model.MaxReportFindings+1)
	if out, err := store.GRPCCampaignReportSnapshot(context.Background(), id); out != nil || !errors.Is(err, model.ErrReportLimit) {
		t.Fatal("oversized native snapshot returned a partial report", err)
	}
}
