package grpcschema

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/descriptorpb"
)

// Reflection descriptors obey local name, dependency and structure budgets.
func TestReflectedDescriptorValidationAndCanonicalization(t *testing.T) {
	schema, err := Compile(context.Background(), Input{Files: []Source{{Name: "remote.proto", Content: `syntax="proto3";package reflected;message E{string s=1;}service S{rpc Call(E)returns(E);}`}}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := FromDescriptorSet(context.Background(), schema.DescriptorSet)
	if err != nil || got.Digest != schema.Digest {
		t.Fatal(got, err)
	}
	var set descriptorpb.FileDescriptorSet
	if err := proto.Unmarshal(schema.DescriptorSet, &set); err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*descriptorpb.FileDescriptorSet){func(s *descriptorpb.FileDescriptorSet) { s.File = append(s.File, s.File[0]) }, func(s *descriptorpb.FileDescriptorSet) { s.File[0].Name = proto.String("../remote.proto") }, func(s *descriptorpb.FileDescriptorSet) { s.File[0].Dependency = []string{"missing.proto"} }, func(s *descriptorpb.FileDescriptorSet) { s.File[0].Syntax = proto.String("editions") }} {
		copy := proto.Clone(&set).(*descriptorpb.FileDescriptorSet)
		change(copy)
		data, _ := proto.Marshal(copy)
		if _, err := FromDescriptorSet(context.Background(), data); err == nil {
			t.Fatal("invalid reflected catalog accepted")
		}
	}
	set.File[0].SourceCodeInfo = &descriptorpb.SourceCodeInfo{Location: []*descriptorpb.SourceCodeInfo_Location{{LeadingComments: proto.String("PRIVATE_COMMENT")}}}
	data, _ := proto.Marshal(&set)
	got, err = FromDescriptorSet(context.Background(), data)
	if err != nil || got.Digest != schema.Digest {
		t.Fatal("source comments changed durable identity", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := FromDescriptorSet(ctx, data); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if _, err := FromDescriptorSet(context.Background(), make([]byte, MaxDescriptorBytes+1)); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
}
