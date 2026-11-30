package db

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/operations"
)

func TestLiveGRPCSchemaDurabilityQuotaAndMigration(t *testing.T) {
	d := performanceDatabase(t)
	ctx := context.Background()
	store := NewGRPCSchemaStore(d.DB)
	in := grpcschema.Input{Files: []grpcschema.Source{{Name: "api.proto", Content: `syntax="proto3"; package acceptance; message E{} service S{rpc Call(E)returns(E);}`}}}
	schema, err := grpcschema.Compile(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	var initial, after struct {
		Bytes int64 `db:"bytes"`
		Rows  int64 `db:"rows"`
	}
	if err := d.DB.Get(&initial, `SELECT used_bytes AS bytes,used_rows AS rows FROM storage_budget`); err != nil {
		t.Fatal(err)
	}
	// Concurrent duplicate uploads must consume storage only once.
	results := make(chan error, 8)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() { defer wg.Done(); _, _, err := store.Save(ctx, schema); results <- err }()
	}
	wg.Wait()
	close(results)
	for err := range results {
		if err != nil {
			t.Fatal(err)
		}
	}
	var count int
	if err := d.DB.Get(&count, `SELECT count(*) FROM grpc_schemas WHERE id=$1`, schema.ID); err != nil || count != 1 {
		t.Fatal(count, err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`DELETE FROM grpc_schemas WHERE id=$1`, schema.ID) })
	// A new store instance reconstructs the full self-contained descriptor set.
	reloaded, err := NewGRPCSchemaStore(d.DB).GetByID(ctx, schema.ID)
	if err != nil || string(reloaded.DescriptorSet) != string(schema.DescriptorSet) || reloaded.Digest != schema.Digest {
		t.Fatal("schema lost after reload", err)
	}
	if err := d.DB.Get(&after, `SELECT used_bytes AS bytes,used_rows AS rows FROM storage_budget`); err != nil || after.Rows != initial.Rows+1 || after.Bytes <= initial.Bytes {
		t.Fatal("schema bypassed quota", initial, after, err)
	}
	var maximum int64
	if err := d.DB.Get(&maximum, `SELECT max_bytes FROM storage_budget`); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = d.DB.Exec(`UPDATE storage_budget SET max_bytes=$1`, maximum) })
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=used_bytes+1`); err != nil {
		t.Fatal(err)
	}
	other := in
	other.Files = append([]grpcschema.Source(nil), in.Files...)
	other.Files[0].Content = strings.ReplaceAll(in.Files[0].Content, "acceptance", "different")
	service := operations.NewEphemeral(operations.Config{GRPCSchemas: store})
	defer func() { _ = service.Close(ctx) }()
	if _, err := service.ImportProto(ctx, other); operations.PublicError(err).Code != "STORAGE_LIMIT" {
		t.Fatal("quota failure hidden", err)
	}
	var failed struct {
		Bytes int64 `db:"bytes"`
		Rows  int64 `db:"rows"`
	}
	if err := d.DB.Get(&failed, `SELECT used_bytes AS bytes,used_rows AS rows FROM storage_budget`); err != nil || failed != after {
		t.Fatal("quota failure drift", after, failed, err)
	}
	if _, err := d.DB.Exec(`UPDATE storage_budget SET max_bytes=$1`, maximum); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := service.ImportProto(canceled, other); !errors.Is(err, context.Canceled) {
		t.Fatal("canceled schema accepted", err)
	}
	// Exercise real rollback SQL: its DELETE releases quota before dropping data.
	for _, name := range []string{"018_grpc_schemas.down.sql", "018_grpc_schemas.up.sql"} {
		source, err := migrationsFS.ReadFile("migrations/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.DB.Exec(string(source)); err != nil {
			t.Fatal(name, err)
		}
	}
	if err := d.DB.Get(&after, `SELECT used_bytes AS bytes,used_rows AS rows FROM storage_budget`); err != nil || after != initial {
		t.Fatal("rollback did not release schema quota", initial, after, err)
	}
	if _, created, err := store.Save(ctx, schema); err != nil || !created {
		t.Fatal("migration did not restore store", created, err)
	}
}
