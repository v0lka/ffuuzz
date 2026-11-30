package operations

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
)

const testProto = `syntax="proto2"; package p; message E { optional string text=1 [default="private-default"]; } service S { rpc Call(E) returns(E); }`

type schemaStoreFake struct {
	mu   sync.Mutex
	rows map[string]model.GRPCSchema
	save func(context.Context, *model.GRPCSchema) error
}

func (f *schemaStoreFake) Save(ctx context.Context, schema *model.GRPCSchema) (*model.GRPCSchema, bool, error) {
	if f.save != nil {
		if err := f.save(ctx, schema); err != nil {
			return nil, false, err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if row, ok := f.rows[schema.ID]; ok {
		return &row, false, nil
	}
	f.rows[schema.ID] = *schema
	return schema, true, nil
}
func (f *schemaStoreFake) GetByID(_ context.Context, id string) (*model.GRPCSchema, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.rows[id]
	if !ok {
		return nil, nil
	}
	return &row, nil
}

func TestProtoImportIsSeparateIdempotentAndRedacted(t *testing.T) {
	store := &schemaStoreFake{rows: map[string]model.GRPCSchema{}}
	s := NewEphemeral(Config{GRPCSchemas: store})
	defer func() { _ = s.Close(context.Background()) }()
	in := grpcschema.Input{Files: []grpcschema.Source{{Name: "api.proto", Content: testProto}}}
	first, err := s.ImportProto(context.Background(), in)
	if err != nil || !first.Created || first.Schema.MethodCount != 1 {
		t.Fatal(first, err)
	}
	again, err := s.ImportProto(context.Background(), in)
	if err != nil || again.Created || again.Schema.ID != first.Schema.ID || !again.Schema.CreatedAt.Equal(first.Schema.CreatedAt) {
		t.Fatal("duplicate import", again, err)
	}
	for _, limit := range []int{0, 1, 50} {
		view, err := s.GRPCSchema(context.Background(), first.Schema.ID, limit, 0)
		if err != nil {
			t.Fatal(err)
		}
		data, _ := json.Marshal(view)
		if strings.Contains(string(data), "private-default") || strings.Contains(string(data), "descriptor_set") || strings.Contains(string(data), "Content") {
			t.Fatal("private source leaked", string(data))
		}
	}
	for _, page := range [][2]int{{-1, 0}, {51, 0}, {1, -1}, {1, 1000001}} {
		if _, err := s.GRPCSchema(context.Background(), first.Schema.ID, page[0], page[1]); PublicError(err).Code != "INVALID_PAGE" {
			t.Fatal(err)
		}
	}
	if _, err := s.GRPCSchema(context.Background(), first.Schema.ID, 1, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ImportProto(context.Background(), grpcschema.Input{Files: []grpcschema.Source{{Name: "bad.proto", Content: "secret malformed source"}}}); PublicError(err).Code != "INVALID_PROTO" || strings.Contains(PublicError(err).Message, "secret") {
		t.Fatal(err)
	}
}

func TestProtoImportCapacityAndShutdown(t *testing.T) {
	entered := make(chan struct{}, 2)
	store := &schemaStoreFake{rows: map[string]model.GRPCSchema{}, save: func(ctx context.Context, _ *model.GRPCSchema) error {
		entered <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}}
	s := NewEphemeral(Config{GRPCSchemas: store})
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	in := grpcschema.Input{Files: []grpcschema.Source{{Name: "api.proto", Content: testProto}}}
	results := make(chan error, 2)
	for range 2 {
		go func() { _, err := s.ImportProto(context.Background(), in); results <- err }()
	}
	for range 2 {
		select {
		case <-entered:
		case <-time.After(2 * time.Second):
			t.Fatal("imports did not reach store")
		}
	}
	if _, err := s.ImportProto(context.Background(), in); PublicError(err).Code != "BUSY" {
		t.Fatal("unbounded compilation", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := s.Close(ctx); err != nil {
		t.Fatal("shutdown did not cancel schema work", err)
	}
	for range 2 {
		if err := <-results; !errors.Is(err, context.Canceled) {
			t.Fatal("wrong cancellation", err)
		}
	}
	if len(store.rows) != 0 {
		t.Fatal("canceled work persisted")
	}
	if _, err := s.ImportProto(context.Background(), in); PublicError(err).Code != "UNAVAILABLE" {
		t.Fatal("accepted after close", err)
	}
}

func TestProtoCatalogPagination(t *testing.T) {
	store := &schemaStoreFake{rows: map[string]model.GRPCSchema{}}
	s := NewEphemeral(Config{GRPCSchemas: store})
	defer func() { _ = s.Close(context.Background()) }()
	in := grpcschema.Input{Files: []grpcschema.Source{{Name: "api.proto", Content: strings.Replace(testProto, "rpc Call(E) returns(E);", "rpc A(E) returns(E); rpc B(E) returns(E);", 1)}}}
	r, err := s.ImportProto(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	first, err := s.GRPCSchema(context.Background(), r.Schema.ID, 1, 0)
	if err != nil || len(first.Methods) != 1 || first.NextOffset == nil || *first.NextOffset != 1 {
		t.Fatal(first, err)
	}
	last, err := s.GRPCSchema(context.Background(), r.Schema.ID, 1, *first.NextOffset)
	if err != nil || last.NextOffset != nil || last.Methods[0].Path == first.Methods[0].Path {
		t.Fatal(last, err)
	}
}
