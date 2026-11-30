package operations

import (
	"context"
	"errors"
	"time"

	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations/jobruntime"
)

// The consumer owns this contract; SQL storage is wired by CLI.
type GRPCSchemaStore interface {
	Save(context.Context, *model.GRPCSchema) (*model.GRPCSchema, bool, error)
	GetByID(context.Context, string) (*model.GRPCSchema, error)
}

// Views expose method types and stream flags, never source or custom options.
type GRPCSchemaView struct {
	ID          string             `json:"id"`
	Digest      string             `json:"digest"`
	CreatedAt   time.Time          `json:"created_at"`
	Entrypoints []string           `json:"entrypoints"`
	FileCount   int                `json:"file_count"`
	MethodCount int                `json:"method_count"`
	Methods     []model.GRPCMethod `json:"methods"`
	NextOffset  *int               `json:"next_offset,omitempty"`
}
type ProtoImportResult struct {
	Created bool           `json:"created"`
	Schema  GRPCSchemaView `json:"schema"`
}

func protoError(err error) error {
	if errors.Is(err, grpcschema.ErrLimit) {
		return Fail("PROTO_LIMIT", "protobuf source, nesting or descriptor limit exceeded", KindTooLarge)
	}
	if errors.Is(err, grpcschema.ErrInvalid) {
		return Fail("INVALID_PROTO", "invalid protobuf sources or missing supplied dependency; use proto2/proto3 with at least one RPC method", KindInvalid)
	}
	return err
}

// ValidateProto gives every transport the same source admission rules.
func ValidateProto(ctx context.Context, in grpcschema.Input) error {
	return protoError(grpcschema.Validate(ctx, in))
}

// ImportProto bounds CPU work across REST and MCP and honors service shutdown.
func (s *GRPCService) ImportProto(ctx context.Context, in grpcschema.Input) (*ProtoImportResult, error) {
	if err := ValidateProto(ctx, in); err != nil {
		return nil, err
	}
	if s.cfg.GRPCSchemas == nil {
		return nil, Fail("UNAVAILABLE", "gRPC schema storage is unavailable", KindUnavailable)
	}
	job, finish, err := s.coordinator.Tasks.Begin(ctx, "proto", 2, 5*time.Second)
	if err != nil {
		return nil, jobruntime.TaskError(err,
			Fail("UNAVAILABLE", "service is shutting down", KindUnavailable),
			Fail("BUSY", "protobuf import capacity reached", KindBusy))
	}
	defer finish()
	compiled, err := grpcschema.Compile(job, in)
	if err != nil {
		return nil, protoError(err)
	}
	if err := job.Err(); err != nil {
		return nil, err
	}
	stored, created, err := s.cfg.GRPCSchemas.Save(job, compiled)
	if err != nil {
		return nil, err
	}
	return &ProtoImportResult{Created: created, Schema: schemaView(stored, 20, 0)}, nil
}

func schemaView(schema *model.GRPCSchema, limit, offset int) GRPCSchemaView {
	view := GRPCSchemaView{ID: schema.ID, Digest: schema.Digest, CreatedAt: schema.CreatedAt, Entrypoints: schema.Entrypoints, FileCount: schema.FileCount, MethodCount: len(schema.Methods), Methods: []model.GRPCMethod{}}
	if offset >= len(schema.Methods) {
		return view
	}
	end := min(offset+limit, len(schema.Methods))
	view.Methods = schema.Methods[offset:end]
	if end < len(schema.Methods) {
		view.NextOffset = &end
	}
	return view
}

// Pagination is shared with MCP so both boundaries enforce identical budgets.
func (s *GRPCService) GRPCSchema(ctx context.Context, id string, limit, offset int) (*GRPCSchemaView, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if limit == 0 {
		limit = 20
	}
	if err := ValidatePage(limit, offset); err != nil {
		return nil, err
	}
	if s.cfg.GRPCSchemas == nil {
		return nil, Fail("UNAVAILABLE", "gRPC schema storage is unavailable", KindUnavailable)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	schema, err := s.cfg.GRPCSchemas.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if schema == nil {
		return nil, Fail("NOT_FOUND", "gRPC schema not found", KindNotFound)
	}
	view := schemaView(schema, limit, offset)
	return &view, nil
}
