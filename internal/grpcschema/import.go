// Package grpcschema compiles bounded, explicitly supplied protobuf sources.
package grpcschema

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/bufbuild/protocompile"
	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"

	"ffuuzz/internal/model"
)

const (
	MaxFiles           = 32
	MaxFileBytes       = 128 << 10
	MaxSourceBytes     = 512 << 10
	MaxJSONBytes       = 4 << 20 // Includes JSON escaping of all source bytes.
	MaxDescriptorBytes = 2 << 20
	MaxMethods         = 256
	MaxTokens          = 65536
	MaxNesting         = 64
)

var (
	ErrInvalid = errors.New("invalid protobuf schema")
	ErrLimit   = errors.New("protobuf schema limit exceeded")
)

// Names are virtual import paths, never paths on the server filesystem.
type Source struct {
	Name    string `json:"name"`
	Content string `json:"content"`
}
type Input struct {
	Files []Source `json:"files"`
}

// Validate rejects excessive syntax work before invoking the compiler.
func Validate(ctx context.Context, in Input) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(in.Files) == 0 {
		return ErrInvalid
	}
	if len(in.Files) > MaxFiles {
		return ErrLimit
	}
	seen := make(map[string]bool, len(in.Files))
	total, tokens := 0, 0
	for _, f := range in.Files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !validName(f.Name) || strings.HasPrefix(f.Name, "google/protobuf/") || seen[f.Name] || f.Content == "" {
			return ErrInvalid
		}
		seen[f.Name] = true
		total += len(f.Content)
		if len(f.Content) > MaxFileBytes || total > MaxSourceBytes {
			return ErrLimit
		}
		n, err := preflight(f.Content)
		if err != nil {
			return err
		}
		tokens += n
		if tokens > MaxTokens {
			return ErrLimit
		}
	}
	return nil
}

// Compile has no filesystem resolver, code generator, plugin or network client.
// Cancellation is cooperative; byte, token and nesting limits bound parser work.
func Compile(ctx context.Context, in Input) (*model.GRPCSchema, error) {
	if err := Validate(ctx, in); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	sources := make(map[string]string, len(in.Files))
	names := make([]string, 0, len(in.Files))
	for _, f := range in.Files {
		sources[f.Name] = f.Content
		names = append(names, f.Name)
	}
	sort.Strings(names)
	// The fallback contains only the compiler's embedded well-known descriptors.
	resolver := protocompile.WithStandardImports(protocompile.ResolverFunc(func(name string) (protocompile.SearchResult, error) {
		if err := ctx.Err(); err != nil {
			return protocompile.SearchResult{}, err
		}
		if !validName(name) {
			return protocompile.SearchResult{}, ErrInvalid
		}
		source, ok := sources[name]
		if !ok {
			return protocompile.SearchResult{}, ErrInvalid
		}
		return protocompile.SearchResult{Source: io.NopCloser(strings.NewReader(source))}, nil
	}))
	compiler := protocompile.Compiler{Resolver: resolver, MaxParallelism: 1}
	files, err := compiler.Compile(ctx, names...)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrInvalid // Compiler diagnostics can quote source literals.
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	set := &descriptorpb.FileDescriptorSet{}
	seen := make(map[string]bool)
	// Walk the dependency closure so later replay needs no external schema lookup.
	var collect func(protoreflect.FileDescriptor) error
	collect = func(f protoreflect.FileDescriptor) error {
		if seen[f.Path()] {
			return nil
		}
		seen[f.Path()] = true
		if len(seen) > MaxFiles+32 {
			return ErrLimit
		}
		if f.Syntax() != protoreflect.Proto2 && f.Syntax() != protoreflect.Proto3 {
			return ErrInvalid
		}
		d := protodesc.ToFileDescriptorProto(f)
		d.SourceCodeInfo = nil
		set.File = append(set.File, d)
		for i := 0; i < f.Imports().Len(); i++ {
			if err := collect(f.Imports().Get(i).FileDescriptor); err != nil {
				return err
			}
		}
		return nil
	}
	methods := make([]model.GRPCMethod, 0)
	// Publish only type names and stream flags; custom options stay internal.
	for _, f := range files {
		if err := collect(f); err != nil {
			return nil, err
		}
		for i := 0; i < f.Services().Len(); i++ {
			service := f.Services().Get(i)
			for j := 0; j < service.Methods().Len(); j++ {
				m := service.Methods().Get(j)
				path := "/" + string(service.FullName()) + "/" + string(m.Name())
				if len(path) > 512 || len(m.Input().FullName()) > 512 || len(m.Output().FullName()) > 512 {
					return nil, ErrLimit
				}
				methods = append(methods, model.GRPCMethod{Path: path, InputType: string(m.Input().FullName()), OutputType: string(m.Output().FullName()), ClientStreaming: m.IsStreamingClient(), ServerStreaming: m.IsStreamingServer()})
				if len(methods) > MaxMethods {
					return nil, ErrLimit
				}
			}
		}
	}
	if len(methods) == 0 {
		return nil, ErrInvalid
	}
	// Sort descriptors and methods so upload order cannot create duplicate schemas.
	sort.Slice(set.File, func(i, j int) bool { return set.File[i].GetName() < set.File[j].GetName() })
	sort.Slice(methods, func(i, j int) bool { return methods[i].Path < methods[j].Path })
	if proto.Size(set) > MaxDescriptorBytes {
		return nil, ErrLimit
	}
	data, err := (proto.MarshalOptions{Deterministic: true}).Marshal(set)
	if err != nil {
		return nil, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	digest := sha256.Sum256(data)
	return &model.GRPCSchema{ID: uuid.NewSHA1(uuid.NameSpaceOID, digest[:]).String(), Digest: hex.EncodeToString(digest[:]), CreatedAt: time.Now().UTC(), Entrypoints: names, FileCount: len(set.File), Methods: methods, DescriptorSet: data}, nil
}
