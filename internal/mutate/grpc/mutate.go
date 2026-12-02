// Package grpcmutate mutates protobuf values and deliberately malformed wire data.
package grpcmutate

import (
	"errors"
	"fmt"
	"math"
	"math/rand"
	"sort"
	"strconv"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"

	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
)

var ErrNotApplicable = errors.New("protobuf operator is not applicable")
var Operators = []string{"field_removal", "numeric_boundary", "oversized_string", "type_substitution", "unknown_field", "invalid_wire_type"}

type Mutation struct {
	Payload  []byte
	Operator string
	Field    string
}
type slot struct {
	message  protoreflect.Message
	field    protoreflect.FieldDescriptor
	path     string
	mapField protoreflect.FieldDescriptor
	mapKey   protoreflect.MapKey
}

// Generate is bounded and deterministic; the caller controls stream position.
func Generate(schema *model.GRPCSchema, method string, payload []byte, operator string, seed int64) (*Mutation, error) {
	if len(payload) > 1<<20 {
		return nil, model.ErrGRPCLimit
	}
	_, methodDescriptor, err := grpcschema.Resolve(schema, method)
	if err != nil {
		return nil, model.ErrGRPCSchema
	}
	m := dynamicpb.NewMessage(methodDescriptor.Input())
	if err := (proto.UnmarshalOptions{RecursionLimit: 64, AllowPartial: true}).Unmarshal(payload, m); err != nil {
		return nil, ErrNotApplicable
	}
	rng := rand.New(rand.NewSource(seed))
	out := &Mutation{Operator: operator}
	if operator == "unknown_field" || operator == "invalid_wire_type" {
		number := protowire.Number(536870911)
		for m.Descriptor().Fields().ByNumber(protoreflect.FieldNumber(number)) != nil && number > 1 {
			number--
		}
		out.Payload = append([]byte(nil), payload...)
		if operator == "unknown_field" {
			out.Payload = protowire.AppendTag(out.Payload, number, protowire.BytesType)
			out.Payload = protowire.AppendString(out.Payload, "ffuuzz-unknown")
		} else {
			out.Payload = protowire.AppendVarint(out.Payload, uint64(number)<<3|6)
		}
		out.Field = "unknown"
		if len(out.Payload) > 1<<20 {
			return nil, ErrNotApplicable
		}
		return out, nil
	}
	var slots []slot
	var walk func(protoreflect.Message, string, int)
	walk = func(current protoreflect.Message, prefix string, depth int) {
		if depth > 16 || len(slots) >= 1024 {
			return
		}
		fields := current.Descriptor().Fields()
		for i := 0; i < fields.Len() && len(slots) < 1024; i++ {
			fd := fields.Get(i)
			path := prefix + string(fd.Name())
			if len(path) > 2048 {
				continue
			}
			slots = append(slots, slot{message: current, field: fd, path: path})
			// Bound container traversal and keep map keys out of public provenance.
			if fd.IsMap() && current.Has(fd) {
				values := current.Get(fd).Map()
				if values.Len() > 1024 {
					continue
				}
				keys := []protoreflect.MapKey{}
				values.Range(func(key protoreflect.MapKey, _ protoreflect.Value) bool { keys = append(keys, key); return true })
				sort.Slice(keys, func(i, j int) bool { return fmt.Sprint(keys[i].Interface()) < fmt.Sprint(keys[j].Interface()) })
				for index, key := range keys {
					if len(slots) >= 1024 {
						break
					}
					valuePath := path + ".value[" + strconv.Itoa(index) + "]"
					if fd.MapValue().Kind() == protoreflect.MessageKind {
						walk(values.Get(key).Message(), valuePath+".", depth+1)
					} else {
						slots = append(slots, slot{message: current, field: fd.MapValue(), path: valuePath, mapField: fd, mapKey: key})
					}
				}
			} else if fd.IsList() && fd.Kind() == protoreflect.MessageKind && current.Has(fd) {
				list := current.Get(fd).List()
				for index := 0; index < list.Len() && len(slots) < 1024; index++ {
					walk(list.Get(index).Message(), path+"["+strconv.Itoa(index)+"].", depth+1)
				}
			} else if fd.Kind() == protoreflect.MessageKind && !fd.IsList() && current.Has(fd) {
				walk(current.Get(fd).Message(), path+".", depth+1)
			}
		}
	}
	walk(m, "", 0)
	var eligible []slot
	for _, s := range slots {
		fd := s.field
		switch operator {
		case "field_removal":
			if s.mapField == nil && s.message.Has(fd) {
				eligible = append(eligible, s)
			}
		case "type_substitution":
			if s.mapField == nil && !fd.IsMap() && !fd.IsList() && s.message == m.ProtoReflect() {
				eligible = append(eligible, s)
			}
		case "numeric_boundary":
			if !fd.IsMap() && numeric(fd.Kind()) {
				eligible = append(eligible, s)
			}
		case "oversized_string":
			if !fd.IsMap() && (fd.Kind() == protoreflect.StringKind || fd.Kind() == protoreflect.BytesKind) {
				eligible = append(eligible, s)
			}
		default:
			return nil, model.ErrGRPCInput
		}
	}
	if len(eligible) == 0 {
		return nil, ErrNotApplicable
	}
	sort.Slice(eligible, func(i, j int) bool { return eligible[i].path < eligible[j].path })
	chosen := eligible[rng.Intn(len(eligible))]
	fd := chosen.field
	out.Field = chosen.path
	if operator == "type_substitution" {
		// Append a conflicting wire representation without normalizing the seed.
		wire := protowire.BytesType
		if fd.Kind() == protoreflect.StringKind || fd.Kind() == protoreflect.BytesKind || fd.Kind() == protoreflect.MessageKind {
			wire = protowire.VarintType
		}
		out.Payload = protowire.AppendTag(append([]byte(nil), payload...), protowire.Number(fd.Number()), wire)
		if wire == protowire.BytesType {
			out.Payload = protowire.AppendString(out.Payload, "wrong-wire")
		} else {
			out.Payload = protowire.AppendVarint(out.Payload, math.MaxUint64)
		}
	} else {
		if operator == "field_removal" {
			chosen.message.Clear(fd)
		} else {
			var value protoreflect.Value
			if operator == "oversized_string" {
				if fd.Kind() == protoreflect.BytesKind {
					value = protoreflect.ValueOfBytes([]byte(strings.Repeat("A", 8192)))
				} else {
					value = protoreflect.ValueOfString(strings.Repeat("A", 8192))
				}
			} else {
				value = boundary(fd.Kind(), rng.Intn(4))
			}
			if chosen.mapField != nil {
				chosen.message.Mutable(chosen.mapField).Map().Set(chosen.mapKey, value)
			} else if fd.IsList() {
				list := chosen.message.Mutable(fd).List()
				if list.Len() == 0 {
					list.Append(value)
				} else {
					list.Set(0, value)
				}
			} else {
				chosen.message.Set(fd, value)
			}
		}
		out.Payload, err = (proto.MarshalOptions{AllowPartial: true, Deterministic: true}).Marshal(m)
		if err != nil {
			return nil, ErrNotApplicable
		}
	}
	if len(out.Payload) > 1<<20 || string(out.Payload) == string(payload) {
		return nil, ErrNotApplicable
	}
	return out, nil
}

func numeric(k protoreflect.Kind) bool {
	return k == protoreflect.BoolKind || k == protoreflect.EnumKind || k == protoreflect.Int32Kind || k == protoreflect.Int64Kind || k == protoreflect.Sint32Kind || k == protoreflect.Sint64Kind || k == protoreflect.Sfixed32Kind || k == protoreflect.Sfixed64Kind || k == protoreflect.Uint32Kind || k == protoreflect.Uint64Kind || k == protoreflect.Fixed32Kind || k == protoreflect.Fixed64Kind || k == protoreflect.FloatKind || k == protoreflect.DoubleKind
}
func boundary(k protoreflect.Kind, n int) protoreflect.Value {
	switch k {
	case protoreflect.BoolKind:
		return protoreflect.ValueOfBool(n%2 == 0)
	case protoreflect.EnumKind:
		return protoreflect.ValueOfEnum(protoreflect.EnumNumber(math.MaxInt32))
	case protoreflect.Int32Kind, protoreflect.Sint32Kind, protoreflect.Sfixed32Kind:
		return protoreflect.ValueOfInt32([]int32{0, -1, math.MinInt32, math.MaxInt32}[n])
	case protoreflect.Int64Kind, protoreflect.Sint64Kind, protoreflect.Sfixed64Kind:
		return protoreflect.ValueOfInt64([]int64{0, -1, math.MinInt64, math.MaxInt64}[n])
	case protoreflect.Uint32Kind, protoreflect.Fixed32Kind:
		return protoreflect.ValueOfUint32([]uint32{0, 1, math.MaxUint32 - 1, math.MaxUint32}[n])
	case protoreflect.Uint64Kind, protoreflect.Fixed64Kind:
		return protoreflect.ValueOfUint64([]uint64{0, 1, math.MaxUint64 - 1, math.MaxUint64}[n])
	case protoreflect.FloatKind:
		return protoreflect.ValueOfFloat32([]float32{0, -math.MaxFloat32, math.MaxFloat32, float32(math.Inf(1))}[n])
	default:
		return protoreflect.ValueOfFloat64([]float64{0, -math.MaxFloat64, math.MaxFloat64, math.NaN()}[n])
	}
}
