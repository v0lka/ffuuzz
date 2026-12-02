package grpcmutate

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/dynamicpb"

	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
)

const protoSource = `syntax="proto3";package mutation;message Nested{int64 n=1;string s=2;}message E{int64 n=1;string s=2;repeated int32 numbers=3;Nested nested=4;map<string,int64> counters=5;repeated Nested children=6;oneof choice{string a=7;int32 b=8;}}service S{rpc Call(E)returns(E);}`

func mutationSeed(t testing.TB) (*model.GRPCSchema, []byte) {
	t.Helper()
	schema, err := grpcschema.Compile(context.Background(), grpcschema.Input{Files: []grpcschema.Source{{Name: "mutate.proto", Content: protoSource}}})
	if err != nil {
		t.Fatal(err)
	}
	_, method, err := grpcschema.Resolve(schema, "/mutation.S/Call")
	if err != nil {
		t.Fatal(err)
	}
	m := dynamicpb.NewMessage(method.Input())
	if err := protojson.Unmarshal([]byte(`{"n":"9223372036854775807","s":"seed","numbers":[1],"nested":{"n":"9","s":"child"},"counters":{"PRIVATE_KEY":"7"},"children":[{"n":"1"}],"a":"oneof"}`), m); err != nil {
		t.Fatal(err)
	}
	data, err := proto.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return schema, data
}

func TestAllProtobufOperatorsAreDeterministicAndBounded(t *testing.T) {
	schema, payload := mutationSeed(t)
	for _, operator := range Operators {
		t.Run(operator, func(t *testing.T) {
			changed := 0
			for seed := int64(0); seed < 32; seed++ {
				a, err := Generate(schema, "/mutation.S/Call", payload, operator, seed)
				if errors.Is(err, ErrNotApplicable) {
					continue
				}
				if err != nil {
					t.Fatal(err)
				}
				b, err := Generate(schema, "/mutation.S/Call", payload, operator, seed)
				if err != nil || !bytes.Equal(a.Payload, b.Payload) || a.Field != b.Field || bytes.Equal(a.Payload, payload) || len(a.Payload) > 1<<20 || strings.Contains(a.Field, "PRIVATE_KEY") {
					t.Fatal(a, b, err)
				}
				changed++
				_, method, _ := grpcschema.Resolve(schema, "/mutation.S/Call")
				decodeErr := proto.Unmarshal(a.Payload, dynamicpb.NewMessage(method.Input()))
				if operator == "invalid_wire_type" {
					if decodeErr == nil {
						t.Fatal("invalid wire accepted")
					}
				} else if decodeErr != nil {
					t.Fatal(operator, decodeErr)
				}
				if operator == "type_substitution" && strings.ContainsAny(a.Field, ".[") {
					t.Fatal("root wire mutation claimed nested field", a.Field)
				}
			}
			if changed == 0 {
				t.Fatal("operator never applied")
			}
		})
	}
}

func TestProtobufContainerAndPresenceCoverage(t *testing.T) {
	schema, payload := mutationSeed(t)
	seen := map[string]bool{}
	for seed := int64(0); seed < 256; seed++ {
		m, err := Generate(schema, "/mutation.S/Call", payload, "numeric_boundary", seed)
		if err == nil {
			seen[m.Field] = true
		}
	}
	for _, path := range []string{"n", "nested.n", "numbers", "counters.value[0]", "children[0].n", "b"} {
		if !seen[path] {
			t.Fatal("missing container/presence coverage", path)
		}
	}
	if _, err := Generate(schema, "/missing.S/Call", payload, "field_removal", 0); !errors.Is(err, model.ErrGRPCSchema) {
		t.Fatal(err)
	}
	if _, err := Generate(schema, "/mutation.S/Call", make([]byte, (1<<20)+1), "unknown_field", 0); !errors.Is(err, model.ErrGRPCLimit) {
		t.Fatal(err)
	}
}

func FuzzProtobufMutationBounds(f *testing.F) {
	schema, seed := mutationSeed(f)
	f.Add(seed, uint8(0), int64(1))
	f.Add([]byte{255}, uint8(5), int64(0))
	f.Fuzz(func(t *testing.T, data []byte, operator uint8, seed int64) {
		if len(data) > 1<<20 {
			return
		}
		m, err := Generate(schema, "/mutation.S/Call", data, Operators[int(operator)%len(Operators)], seed)
		if err == nil && (len(m.Payload) > 1<<20 || bytes.Equal(m.Payload, data)) {
			t.Fatal("mutation contract broken")
		}
	})
}
