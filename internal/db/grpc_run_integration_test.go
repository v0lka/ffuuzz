package db

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/grpcflow"
	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

// This target measures scheduling without making requests outside the disposable test.
type runHistoryTarget struct{ calls atomic.Int32 }

func (*runHistoryTarget) Check(context.Context, *model.GRPCSchema, model.GRPCReplayInput) error {
	return nil
}
func (*runHistoryTarget) Payloads(context.Context, *model.GRPCSchema, model.GRPCReplayInput) ([][]byte, error) {
	return [][]byte{{10, 4, 's', 'e', 'e', 'd'}}, nil
}
func (r *runHistoryTarget) Replay(context.Context, *model.GRPCSchema, model.GRPCReplayInput) (*model.GRPCReplayResult, error) {
	r.calls.Add(1)
	return &model.GRPCReplayResult{Exchange: model.GRPCExchange{}, Stats: model.GRPCReplayStats{Attempts: 1}}, nil
}

// Exercise real JSONB persistence, privacy projections and recovery at full quota.
func TestLiveGRPCRunManifestReloadReportAndRecovery(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	schemas := NewGRPCSchemaStore(d.DB)
	schema, err := grpcschema.Compile(ctx, grpcschema.Input{Files: []grpcschema.Source{{Name: "run.proto", Content: `syntax="proto3"; package runhistory; message E{string text=1;} service S{rpc Call(E)returns(E);}`}}})
	if err != nil {
		t.Fatal(err)
	}
	schema, _, err = schemas.Save(ctx, schema)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM grpc_schemas WHERE id=$1`, schema.ID) })
	history := NewGRPCHistoryStore(d.DB)
	target := &runHistoryTarget{}
	s := grpcflow.New(history, schemas, target)
	dirty := true
	s.Build = &model.BuildInfo{Release: "v1.2.3", Revision: "abcdef1234567", Dirty: &dirty, SourceSHA256: strings.Repeat("a", 64), GoVersion: "go1.27.3"}
	t.Cleanup(func() { _ = s.Close(ctx) })
	started, err := s.Start(ctx, model.GRPCCampaignInput{
		Request: model.GRPCReplayInput{SchemaID: schema.ID, TargetURL: "https://private.invalid", Method: "/runhistory.S/Call", RequestJSON: `{"text":"PRIVATE_SEED"}`, Metadata: map[string][]string{"authorization": {"PRIVATE_TOKEN"}}, TLS: model.GRPCReplayTLS{ClientKeyPEM: "PRIVATE_TLS"}},
		Seed:    math.MaxInt64, MaxTests: 1, MaxRPCs: 3, RPS: 1000, Operators: []string{"field_removal"},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM grpc_objects WHERE id=$1 OR parent_id=$1`, started.ID) })
	var finished *model.GRPCCampaign
	for deadline := time.Now().Add(3 * time.Second); time.Now().Before(deadline); {
		finished, err = s.Campaign(ctx, started.ID)
		if err != nil || finished.Status != "RUNNING" {
			break
		}
		time.Sleep(time.Millisecond)
	}
	if err != nil || finished.Status != "FINISHED" || finished.CompletionReason != model.RunTestLimit || finished.FinishedAt == nil {
		t.Fatal("native run did not persist completion", finished, err)
	}
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
	// A newly constructed service loads the same manifest without rerunning the target.
	reloaded := grpcflow.New(NewGRPCHistoryStore(d.DB), schemas, target)
	defer func() { _ = reloaded.Close(ctx) }()
	got, err := reloaded.Campaign(ctx, started.ID)
	if err != nil || got.Run == nil || got.Run.Seed != math.MaxInt64 || got.Run.SchemaDigest != schema.Digest || got.Run.ID != got.ID || target.calls.Load() != 3 {
		t.Fatal("run provenance was not durable", got, err, target.calls.Load())
	}
	if got.Run.Build == nil || got.Run.Build.SourceSHA256 != s.Build.SourceSHA256 {
		t.Fatal("build identity was not durable", got.Run.Build)
	}
	// A lost-ack retry is allowed, but stale progress and changed manifests are rejected.
	row, err := history.Get(ctx, "campaign", got.ID)
	if err != nil || row == nil {
		t.Fatal(err)
	}
	if err := history.Save(ctx, *row); err != nil {
		t.Fatal("identical terminal retry was rejected", err)
	}
	stale := *row
	stale.Status = "RUNNING"
	stale.Data, _ = json.Marshal(started)
	if err := history.Save(ctx, stale); err == nil {
		t.Fatal("stale progress reopened a completed run")
	}
	changed := *got
	changedManifest := *got.Run
	changedManifest.Seed--
	changed.Run = &changedManifest
	changedRow := *row
	changedRow.Data, _ = json.Marshal(changed)
	if err := history.Save(ctx, changedRow); err == nil {
		t.Fatal("stored run manifest was mutable")
	}
	// Unknown private extensions cannot enter report snapshots or typed page results.
	if _, err := d.DB.Exec(`UPDATE grpc_objects SET data=jsonb_set(jsonb_set(data,'{run,private_extra}','"PRIVATE_EXTENSION"'),'{run,build,private_extra}','"PRIVATE_BUILD_EXTENSION"') WHERE id=$1`, got.ID); err != nil {
		t.Fatal(err)
	}
	snapshot, err := history.GRPCCampaignReportSnapshot(ctx, got.ID)
	if err != nil || snapshot == nil || snapshot.Campaign.Run == nil || snapshot.Campaign.Run.Seed != math.MaxInt64 || snapshot.Campaign.CompletionReason != model.RunTestLimit || snapshot.Campaign.StartedAt == nil || snapshot.Campaign.FinishedAt == nil {
		t.Fatal("report projection dropped run history", err)
	}
	build := snapshot.Campaign.Run.Build
	if build == nil || build.Release != s.Build.Release || build.Revision != s.Build.Revision || build.SourceSHA256 != s.Build.SourceSHA256 || build.GoVersion != s.Build.GoVersion || build.Dirty == nil || !*build.Dirty {
		t.Fatal("report projection dropped build identity", build)
	}
	data, err := json.Marshal(snapshot)
	if err != nil || strings.Contains(string(data), "PRIVATE_") || strings.Contains(string(data), "private.invalid") {
		t.Fatal("private inputs crossed the report boundary", err)
	}
	// Model an interrupted process by retaining an active row with no live executor.
	interrupted := *got
	interrupted.ID, interrupted.Status, interrupted.FinishedAt, interrupted.CompletionReason = uuid.NewString(), "RUNNING", nil, ""
	manifest := *got.Run
	manifest.ID = interrupted.ID
	interrupted.Run = &manifest
	data, _ = json.Marshal(interrupted)
	var reserved map[string]any
	if err := json.Unmarshal(data, &reserved); err != nil {
		t.Fatal(err)
	}
	reserved["_reserve"] = strings.Repeat(" ", 1024)
	data, _ = json.Marshal(reserved)
	if err := history.Save(ctx, model.GRPCObject{ID: interrupted.ID, Kind: "campaign", Status: "RUNNING", CreatedAt: interrupted.CreatedAt, Data: data}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM grpc_objects WHERE id=$1`, interrupted.ID) })
	var maximum struct {
		Bytes int64 `db:"max_bytes"`
		Rows  int64 `db:"max_rows"`
	}
	if err := d.DB.Get(&maximum, `SELECT max_bytes,max_rows FROM storage_budget`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = d.DB.Exec(`UPDATE storage_budget SET max_bytes=$1,max_rows=$2`, maximum.Bytes, maximum.Rows)
	}()
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=used_bytes,max_rows=used_rows`); err != nil {
		t.Fatal(err)
	}
	if err := history.Recover(ctx); err != nil {
		t.Fatal("run recovery failed at full quota", err)
	}
	recovered, err := reloaded.Campaign(ctx, interrupted.ID)
	if err != nil || recovered.Status != "INTERRUPTED" || recovered.CompletionReason != model.RunProcessInterrupted || recovered.FinishedAt == nil || recovered.Run.Seed != math.MaxInt64 || target.calls.Load() != 3 {
		t.Fatal("recovery changed inputs or repeated RPCs", recovered, err, target.calls.Load())
	}
}
