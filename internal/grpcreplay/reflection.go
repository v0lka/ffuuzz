package grpcreplay

import (
	"context"
	"errors"
	"io"
	"sort"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	v1 "google.golang.org/grpc/reflection/grpc_reflection_v1"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"

	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
)

// Discovery reuses target/TLS/auth validation and accounts each protocol fallback.
func (c *Client) CheckDiscovery(in model.GRPCReplayInput) error {
	if in.Stream || in.Messages != nil || in.RequestJSON != "" || in.PayloadB64 != nil || in.MaxMessages != 0 || in.MaxTotalBytes != 0 {
		return ErrInvalid
	}
	in.Method = "/grpc.reflection.v1.ServerReflection/ServerReflectionInfo"
	if err := Validate(in); err != nil {
		return err
	}
	_, err := prepareTLS(strings.HasPrefix(in.TargetURL, "https://"), in.TLS)
	return err
}

func (c *Client) Discover(ctx context.Context, in model.GRPCReplayInput) (*model.GRPCSchema, error) {
	if err := c.CheckDiscovery(in); err != nil {
		return nil, err
	}
	in.Method = "/grpc.reflection.v1.ServerReflection/ServerReflectionInfo"
	in.RequestJSON = ""
	in.PayloadB64 = nil
	in.Messages = nil
	in.Stream = false
	if err := Validate(in); err != nil {
		return nil, err
	}
	if _, err := prepareTLS(strings.HasPrefix(in.TargetURL, "https://"), in.TLS); err != nil {
		return nil, err
	}
	for _, legacy := range []bool{false, true} {
		schema, err := c.discoverVersion(ctx, in, legacy)
		if status.Code(err) != codes.Unimplemented || legacy {
			return schema, err
		}
	}
	return nil, ErrSchema
}

func (c *Client) discoverVersion(ctx context.Context, in model.GRPCReplayInput, legacy bool) (*model.GRPCSchema, error) {
	rpc, cancel, release, _, conn, _, err := c.begin(ctx, in)
	if err != nil {
		return nil, err
	}
	defer cancel()
	defer release()
	defer func() { _ = conn.Close() }()
	// V1 and v1alpha share protobuf wire fields but use distinct RPC paths.
	path := "/grpc.reflection.v1.ServerReflection/ServerReflectionInfo"
	if legacy {
		path = "/grpc.reflection.v1alpha.ServerReflection/ServerReflectionInfo"
	}
	stream, err := conn.NewStream(rpc, &grpc.StreamDesc{ClientStreams: true, ServerStreams: true}, path, grpc.ForceCodec(rawCodec{}), grpc.MaxCallRecvMsgSize(grpcschema.MaxDescriptorBytes), grpc.MaxRetryRPCBufferSize(0))
	if err != nil {
		return nil, err
	}
	_ = stream.Context()
	requests := 0
	total := 0
	descriptors := map[string]*descriptorpb.FileDescriptorProto{}
	query := func(req *v1.ServerReflectionRequest) (*v1.ServerReflectionResponse, error) {
		requests++
		if requests > 64 {
			return nil, ErrLimit
		}
		data, e := proto.Marshal(req)
		if e != nil {
			return nil, ErrSchema
		}
		// A closed sender must still read the peer's status (including fallback).
		if e = stream.SendMsg(&data); e != nil && !errors.Is(e, io.EOF) {
			return nil, e
		}
		var response []byte
		if e = stream.RecvMsg(&response); e != nil {
			return nil, e
		}
		total += len(response)
		if total > 4<<20 {
			return nil, ErrLimit
		}
		out := &v1.ServerReflectionResponse{}
		if e = (proto.UnmarshalOptions{RecursionLimit: 128}).Unmarshal(response, out); e != nil {
			return nil, ErrSchema
		}
		if fail := out.GetErrorResponse(); fail != nil {
			return nil, status.Error(codes.Code(fail.GetErrorCode()), "reflection request failed")
		}
		return out, nil
	}
	listed, err := query(&v1.ServerReflectionRequest{MessageRequest: &v1.ServerReflectionRequest_ListServices{ListServices: ""}})
	if err != nil {
		return nil, err
	}
	services := listed.GetListServicesResponse().GetService()
	if len(services) == 0 || len(services) > 32 {
		return nil, ErrLimit
	}
	for _, service := range services {
		if service.GetName() == "" || len(service.GetName()) > 512 {
			return nil, ErrSchema
		}
		response, err := query(&v1.ServerReflectionRequest{MessageRequest: &v1.ServerReflectionRequest_FileContainingSymbol{FileContainingSymbol: service.GetName()}})
		if err != nil {
			return nil, err
		}
		for _, data := range response.GetFileDescriptorResponse().GetFileDescriptorProto() {
			f := &descriptorpb.FileDescriptorProto{}
			if err := (proto.UnmarshalOptions{RecursionLimit: 128}).Unmarshal(data, f); err != nil {
				return nil, ErrSchema
			}
			if old := descriptors[f.GetName()]; old != nil && !proto.Equal(old, f) {
				return nil, ErrSchema
			}
			descriptors[f.GetName()] = f
			if len(descriptors) > 64 {
				return nil, ErrLimit
			}
		}
	}
	// Reflection peers must supply a complete dependency closure; no remote imports.
	set := &descriptorpb.FileDescriptorSet{}
	names := make([]string, 0, len(descriptors))
	for name := range descriptors {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		set.File = append(set.File, descriptors[name])
	}
	data, err := proto.Marshal(set)
	if err != nil {
		return nil, ErrSchema
	}
	return grpcschema.FromDescriptorSet(ctx, data)
}
