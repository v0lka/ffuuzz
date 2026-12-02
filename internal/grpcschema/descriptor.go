package grpcschema

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"sort"
	"time"

	"github.com/google/uuid"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	"ffuuzz/internal/model"
)

// Network descriptors receive the same size, nesting and catalog budgets as files.
func FromDescriptorSet(ctx context.Context, data []byte) (*model.GRPCSchema, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > MaxDescriptorBytes {
		return nil, ErrLimit
	}
	set := &descriptorpb.FileDescriptorSet{}
	if err := (proto.UnmarshalOptions{RecursionLimit: 128}).Unmarshal(data, set); err != nil {
		return nil, ErrInvalid
	}
	if len(set.File) == 0 || len(set.File) > 64 {
		return nil, ErrLimit
	}
	seen := map[string]bool{}
	nodes := 0
	var visit func([]*descriptorpb.DescriptorProto, int) error
	visit = func(messages []*descriptorpb.DescriptorProto, depth int) error {
		if depth > 32 {
			return ErrLimit
		}
		for _, m := range messages {
			nodes += 1 + len(m.Field) + len(m.EnumType) + len(m.Extension)
			if nodes > 16384 {
				return ErrLimit
			}
			if err := visit(m.NestedType, depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	for _, f := range set.File {
		if !validName(f.GetName()) || seen[f.GetName()] || (f.GetSyntax() != "" && f.GetSyntax() != "proto2" && f.GetSyntax() != "proto3") {
			return nil, ErrInvalid
		}
		seen[f.GetName()] = true
		f.SourceCodeInfo = nil
		if err := visit(f.MessageType, 0); err != nil {
			return nil, err
		}
	}
	files, err := protodesc.NewFiles(set)
	if err != nil {
		return nil, ErrInvalid
	}
	methods := []model.GRPCMethod{}
	names := []string{}
	files.RangeFiles(func(f protoreflect.FileDescriptor) bool {
		names = append(names, f.Path())
		for i := 0; i < f.Services().Len(); i++ {
			s := f.Services().Get(i)
			for j := 0; j < s.Methods().Len(); j++ {
				m := s.Methods().Get(j)
				path := "/" + string(s.FullName()) + "/" + string(m.Name())
				if len(path) > 512 || len(m.Input().FullName()) > 512 || len(m.Output().FullName()) > 512 {
					err = ErrLimit
					return false
				}
				methods = append(methods, model.GRPCMethod{Path: path, InputType: string(m.Input().FullName()), OutputType: string(m.Output().FullName()), ClientStreaming: m.IsStreamingClient(), ServerStreaming: m.IsStreamingServer()})
			}
		}
		return len(methods) <= MaxMethods
	})
	if err != nil {
		return nil, err
	}
	if len(methods) == 0 || len(methods) > MaxMethods {
		return nil, ErrLimit
	}
	sort.Strings(names)
	sort.Slice(methods, func(i, j int) bool { return methods[i].Path < methods[j].Path })
	sort.Slice(set.File, func(i, j int) bool { return set.File[i].GetName() < set.File[j].GetName() })
	data, err = (proto.MarshalOptions{Deterministic: true}).Marshal(set)
	if err != nil {
		return nil, ErrInvalid
	}
	digest := sha256.Sum256(data)
	return &model.GRPCSchema{ID: uuid.NewSHA1(uuid.NameSpaceOID, digest[:]).String(), Digest: hex.EncodeToString(digest[:]), CreatedAt: time.Now().UTC(), Entrypoints: names, FileCount: len(set.File), Methods: methods, DescriptorSet: data}, ctx.Err()
}

// Resolve never contacts a server or the filesystem.
func Resolve(schema *model.GRPCSchema, path string) (*protoregistry.Files, protoreflect.MethodDescriptor, error) {
	if schema == nil || len(schema.DescriptorSet) == 0 || len(schema.DescriptorSet) > MaxDescriptorBytes {
		return nil, nil, ErrInvalid
	}
	var set descriptorpb.FileDescriptorSet
	if err := (proto.UnmarshalOptions{RecursionLimit: 128}).Unmarshal(schema.DescriptorSet, &set); err != nil {
		return nil, nil, ErrInvalid
	}
	files, err := protodesc.NewFiles(&set)
	if err != nil {
		return nil, nil, ErrInvalid
	}
	var method protoreflect.MethodDescriptor
	files.RangeFiles(func(f protoreflect.FileDescriptor) bool {
		for i := 0; i < f.Services().Len(); i++ {
			s := f.Services().Get(i)
			for j := 0; j < s.Methods().Len(); j++ {
				m := s.Methods().Get(j)
				if "/"+string(s.FullName())+"/"+string(m.Name()) == path {
					method = m
					return false
				}
			}
		}
		return true
	})
	if method == nil {
		return nil, nil, ErrInvalid
	}
	return files, method, nil
}
