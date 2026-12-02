package grpcschema

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

const echoProto = `syntax = "proto3"; package example;
// private-source-comment
message Request { string text = 1; optional int64 count = 2; }
service Echo { rpc Unary(Request) returns(Request); rpc Chat(stream Request) returns(stream Request); }`

func TestCompileRoundTripAndDeterministicCatalog(t *testing.T) {
	input := Input{Files: []Source{{"api/echo.proto", echoProto}}}
	schema, err := Compile(context.Background(), input)
	if err != nil {
		t.Fatal(err)
	}
	if len(schema.Methods) != 2 || schema.FileCount != 1 || schema.Methods[0].Path != "/example.Echo/Chat" || !schema.Methods[0].ClientStreaming || !schema.Methods[0].ServerStreaming || schema.Methods[1].ClientStreaming {
		t.Fatalf("wrong catalog: %+v", schema)
	}
	if strings.Contains(string(schema.DescriptorSet), "private-source-comment") {
		t.Fatal("source comments retained")
	}
	var set descriptorpb.FileDescriptorSet
	if err := proto.Unmarshal(schema.DescriptorSet, &set); err != nil {
		t.Fatal(err)
	}
	files, err := protodesc.NewFiles(&set)
	if err != nil {
		t.Fatal(err)
	}
	descriptor, err := files.FindDescriptorByName("example.Request")
	if err != nil {
		t.Fatal(err)
	}
	message := dynamicpb.NewMessage(descriptor.(protoreflect.MessageDescriptor))
	if err := protojson.Unmarshal([]byte(`{"text":"round trip","count":"9223372036854775807"}`), message); err != nil {
		t.Fatal(err)
	}
	wire, err := proto.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	restored := dynamicpb.NewMessage(message.Descriptor())
	if err := proto.Unmarshal(wire, restored); err != nil || !proto.Equal(message, restored) {
		t.Fatal("descriptor unusable for wire payload", err)
	}
	again, err := Compile(context.Background(), Input{Files: []Source{{"api/echo.proto", strings.ReplaceAll(echoProto, "private-source-comment", "another-comment")}}})
	if err != nil || schema.ID != again.ID || schema.Digest != again.Digest {
		t.Fatal("comments changed schema identity", err)
	}
}

func TestExplicitDependenciesAndWellKnownTypes(t *testing.T) {
	input := Input{Files: []Source{
		{"api.proto", `syntax="proto3"; package p; import "types.proto"; import "google/protobuf/empty.proto"; service API { rpc Call(Request) returns(google.protobuf.Empty); }`},
		{"types.proto", `syntax="proto3"; package p; message Request { map<string,int64> values = 1; oneof choice { string a = 2; bytes b = 3; } }`},
	}}
	schema, err := Compile(context.Background(), input)
	if err != nil || schema.FileCount != 3 || schema.Methods[0].OutputType != "google.protobuf.Empty" {
		t.Fatal("dependencies lost", schema, err)
	}
	input.Files[0], input.Files[1] = input.Files[1], input.Files[0]
	again, err := Compile(context.Background(), input)
	if err != nil || schema.ID != again.ID || !reflect.DeepEqual(schema.Entrypoints, again.Entrypoints) {
		t.Fatal("upload order changed identity", err)
	}
}

func TestProto2AndRecursiveTypes(t *testing.T) {
	source := `syntax='proto2'; package old; message Node { optional Node child=1; optional string label=2 [default='hello \'world\'']; } service API { rpc Call(Node) returns(Node); }`
	if _, err := Compile(context.Background(), Input{Files: []Source{{"old.proto", source}}}); err != nil {
		t.Fatal(err)
	}
}

func TestUnsafeAndInvalidSchemas(t *testing.T) {
	for _, name := range []string{"/tmp/a.proto", "../a.proto", "a/../a.proto", "a//b.proto", "./a.proto", "C:/a.proto", `a\b.proto`, "https://test/a.proto", "a%2fb.proto", "a.proto\x00", "google/protobuf/empty.proto", "a.txt"} {
		t.Run(name, func(t *testing.T) {
			_, err := Compile(context.Background(), Input{Files: []Source{{name, echoProto}}})
			if !errors.Is(err, ErrInvalid) {
				t.Fatal("unsafe name accepted", name, err)
			}
		})
	}
	for _, source := range []string{
		`syntax="proto3"; import "/etc/passwd.proto";`,
		`syntax="proto3"; import "../secret.proto";`,
		`syntax="proto3"; import "https://test/remote.proto";`,
		`syntax="proto3"; import "absent.proto";`,
		`syntax="proto3"; message Only { string name=1; }`,
		`syntax="proto3"; message Bad { string private_literal = invalid; }`,
		`edition="2023"; message E {} service S { rpc Call(E) returns(E); }`,
		echoProto + ` /* unterminated`, echoProto + ` "unterminated`, echoProto + "\x00",
	} {
		if _, err := Compile(context.Background(), Input{Files: []Source{{"api.proto", source}}}); !errors.Is(err, ErrInvalid) {
			t.Fatal("invalid schema accepted", err)
		}
	}
	cycles := Input{Files: []Source{{"a.proto", `syntax="proto3"; import "b.proto";`}, {"b.proto", `syntax="proto3"; import "a.proto";`}}}
	if _, err := Compile(context.Background(), cycles); !errors.Is(err, ErrInvalid) {
		t.Fatal("import cycle accepted", err)
	}
	if err := Validate(context.Background(), Input{Files: []Source{{"a.proto", echoProto}, {"a.proto", echoProto}}}); !errors.Is(err, ErrInvalid) {
		t.Fatal("duplicate names accepted", err)
	}
}

func TestSourceAndWorkBudgets(t *testing.T) {
	for name, in := range map[string]Input{
		"file-count": {Files: make([]Source, MaxFiles+1)},
		"file-size":  {Files: []Source{{"a.proto", strings.Repeat(" ", MaxFileBytes+1)}}},
		"nesting":    {Files: []Source{{"a.proto", strings.Repeat("message M {", MaxNesting+1) + strings.Repeat("}", MaxNesting+1)}}},
		"identifier": {Files: []Source{{"a.proto", "message " + strings.Repeat("a", 129) + " {}"}}},
		"tokens":     {Files: []Source{{"a.proto", strings.Repeat(";", MaxTokens+1)}}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := Validate(context.Background(), in); !errors.Is(err, ErrLimit) {
				t.Fatal(err)
			}
		})
	}
	var files []Source
	for i := 0; i < 5; i++ {
		files = append(files, Source{fmt.Sprintf("a%d.proto", i), strings.Repeat(" ", MaxFileBytes)})
	}
	if err := Validate(context.Background(), Input{Files: files}); !errors.Is(err, ErrLimit) {
		t.Fatal("total source limit", err)
	}
	methods := strings.Builder{}
	methods.WriteString(`syntax="proto3"; message E {} service S {`)
	for i := 0; i <= MaxMethods; i++ {
		fmt.Fprintf(&methods, "rpc Call%d(E) returns(E);", i)
	}
	methods.WriteString("}")
	if _, err := Compile(context.Background(), Input{Files: []Source{{"api.proto", methods.String()}}}); !errors.Is(err, ErrLimit) {
		t.Fatal("method budget", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Compile(ctx, Input{Files: []Source{{"api.proto", echoProto}}}); !errors.Is(err, context.Canceled) {
		t.Fatal("cancellation ignored", err)
	}
}

func FuzzCompileBoundedSources(f *testing.F) {
	f.Add(echoProto)
	f.Add(`syntax="proto3"; import "../x.proto";`)
	f.Fuzz(func(t *testing.T, source string) {
		if len(source) > 8192 {
			t.Skip()
		}
		schema, err := Compile(context.Background(), Input{Files: []Source{{"fuzz.proto", source}}})
		if err == nil && (len(schema.DescriptorSet) > MaxDescriptorBytes || len(schema.Methods) == 0) {
			t.Fatal("compiler bypassed budgets")
		}
	})
}
