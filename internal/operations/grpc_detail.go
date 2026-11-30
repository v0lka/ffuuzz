package operations

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"ffuuzz/internal/grpcschema"
	"ffuuzz/internal/model"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/dynamicpb"
)

type GRPCMessageView struct {
	Index       int    `json:"index"`
	Bytes       int    `json:"bytes"`
	Truncated   bool   `json:"truncated"`
	JSON        any    `json:"json,omitempty"`
	Unavailable string `json:"unavailable,omitempty"`
}

type GRPCExchangeView struct {
	Method             string              `json:"method"`
	SchemaID           string              `json:"schema_id"`
	ClientStreaming    bool                `json:"client_streaming"`
	ServerStreaming    bool                `json:"server_streaming"`
	StatusCode         int32               `json:"status_code"`
	StatusMessage      string              `json:"status_message,omitempty"`
	StatusDetailsBytes int                 `json:"status_details_bytes"`
	DurationMs         int64               `json:"duration_ms"`
	RequestMetadata    map[string][]string `json:"request_metadata"`
	ResponseHeaders    map[string][]string `json:"response_headers"`
	ResponseTrailers   map[string][]string `json:"response_trailers"`
	Requests           []GRPCMessageView   `json:"requests"`
	Responses          []GRPCMessageView   `json:"responses"`
	RequestCount       int                 `json:"request_count"`
	ResponseCount      int                 `json:"response_count"`
	Truncated          bool                `json:"truncated"`
}

type GRPCDetailView struct {
	ID         string           `json:"id"`
	Kind       string           `json:"kind"`
	Redacted   bool             `json:"redacted"`
	Incomplete bool             `json:"incomplete"`
	Exchange   GRPCExchangeView `json:"exchange"`
}

// GRPCDetail is an explicit REST inspection; raw values never enter MCP tools or lists.
func (s *GRPCService) GRPCDetail(ctx context.Context, kind, id string, raw bool) (*GRPCDetailView, error) {
	id, err := NormalizeID(id)
	if err != nil {
		return nil, err
	}
	if s.cfg.GRPCFlow == nil {
		return nil, Fail("UNAVAILABLE", "gRPC history is unavailable", KindUnavailable)
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out := &GRPCDetailView{ID: id, Kind: kind, Redacted: !raw}
	var ex model.GRPCExchange
	switch kind {
	case "recording":
		r, err := s.cfg.GRPCFlow.Recording(ctx, id)
		if err != nil {
			return nil, grpcReplayError(err)
		}
		if r == nil {
			return nil, Fail("NOT_FOUND", "gRPC recording not found", KindNotFound)
		}
		ex, out.Incomplete = r.Exchange, r.Incomplete
	case "finding":
		f, err := s.cfg.GRPCFlow.Finding(ctx, id)
		if err != nil {
			return nil, grpcReplayError(err)
		}
		if f == nil {
			return nil, Fail("NOT_FOUND", "gRPC finding not found", KindNotFound)
		}
		ex, out.Incomplete = f.Evidence, f.EvidenceTruncated
	default:
		return nil, Fail("INVALID_KIND", "invalid gRPC detail kind", KindInvalid)
	}
	var method protoreflect.MethodDescriptor
	var resolver *dynamicpb.Types
	if s.cfg.GRPCSchemas != nil && ex.SchemaID != "" {
		schema, err := s.cfg.GRPCSchemas.GetByID(ctx, ex.SchemaID)
		if err != nil {
			return nil, err
		}
		files, resolved, resolveErr := grpcschema.Resolve(schema, ex.Method)
		if resolveErr == nil {
			method = resolved
			resolver = dynamicpb.NewTypes(files)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	budget := 64 << 10
	v := GRPCExchangeView{Method: ex.Method, SchemaID: ex.SchemaID, ClientStreaming: ex.ClientStreaming, ServerStreaming: ex.ServerStreaming, StatusCode: ex.StatusCode, StatusDetailsBytes: len(ex.StatusDetails), DurationMs: ex.DurationMs, RequestCount: len(ex.Requests), ResponseCount: len(ex.Responses)}
	if ex.StatusMessage != "" {
		v.StatusMessage = "[redacted]"
		if raw {
			v.StatusMessage = boundedGRPCText(ex.StatusMessage, 512, &v.Truncated)
		}
	}
	v.RequestMetadata = grpcMetadataView(ex.RequestMetadata, raw, &v.Truncated)
	v.ResponseHeaders = grpcMetadataView(ex.ResponseHeaders, raw, &v.Truncated)
	v.ResponseTrailers = grpcMetadataView(ex.ResponseTrailers, raw, &v.Truncated)
	var input, output protoreflect.MessageDescriptor
	if method != nil {
		input, output = method.Input(), method.Output()
	}
	v.Requests = grpcMessageViews(ctx, ex.Requests, input, resolver, raw, &budget, &v.Truncated)
	v.Responses = grpcMessageViews(ctx, ex.Responses, output, resolver, raw, &budget, &v.Truncated)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out.Exchange = v
	return out, nil
}

// Metadata is bounded independently of storage; binary values are explicit base64.
func grpcMetadataView(source map[string][][]byte, raw bool, truncated *bool) map[string][]string {
	out := map[string][]string{}
	keys := make([]string, 0, len(source))
	for key := range source {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for i, key := range keys {
		if i >= 32 {
			*truncated = true
			break
		}
		if len(key) > 128 {
			*truncated = true
			continue
		}
		out[key] = []string{}
		for j, value := range source[key] {
			if j >= 2 {
				*truncated = true
				break
			}
			text := "[redacted]"
			if raw {
				if len(value) > 384 {
					value = value[:384]
					*truncated = true
				}
				text = string(value)
				if strings.HasSuffix(strings.ToLower(key), "-bin") {
					text = base64.StdEncoding.EncodeToString(value)
				}
			}
			out[key] = append(out[key], text)
		}
	}
	return out
}

func boundedGRPCText(text string, limit int, truncated *bool) string {
	if len(text) > limit {
		*truncated = true
		return text[:limit]
	}
	return text
}

// Decode only complete bounded messages. Missing schemas and malformed wire stay explicit.
func grpcMessageViews(ctx context.Context, messages []model.GRPCMessage, desc protoreflect.MessageDescriptor, resolver *dynamicpb.Types, raw bool, budget *int, truncated *bool) []GRPCMessageView {
	views := []GRPCMessageView{}
	for i, m := range messages {
		if i >= 8 || ctx.Err() != nil {
			*truncated = true
			break
		}
		v := GRPCMessageView{Index: i, Bytes: len(m.Payload), Truncated: m.Truncated}
		switch {
		case m.Truncated:
			v.Unavailable = "incomplete_message"
			*truncated = true
		case desc == nil:
			v.Unavailable = "schema_unavailable"
		case len(m.Payload) > 128<<10:
			v.Unavailable = "message_limit"
			*truncated = true
		default:
			message := dynamicpb.NewMessage(desc)
			if err := (proto.UnmarshalOptions{RecursionLimit: 32, Resolver: resolver}).Unmarshal(m.Payload, message); err != nil {
				v.Unavailable = "invalid_protobuf"
				break
			}
			data, err := (protojson.MarshalOptions{Resolver: resolver}).Marshal(message)
			if err != nil {
				v.Unavailable = "json_unavailable"
				break
			}
			if len(data) > 8192 || len(data) > *budget {
				v.Unavailable = "preview_limit"
				*truncated = true
				break
			}
			var value any
			if json.Unmarshal(data, &value) != nil {
				v.Unavailable = "json_unavailable"
				break
			}
			if !raw {
				value = redactGRPCMessage(value, desc, 0)
			}
			encoded, _ := json.Marshal(value)
			if len(encoded) > *budget {
				v.Unavailable = "preview_limit"
				*truncated = true
				break
			}
			*budget -= len(encoded)
			v.JSON = value
		}
		views = append(views, v)
	}
	return views
}

// Map keys are user data too; only schema-defined field names survive redaction.
func redactGRPCMessage(value any, desc protoreflect.MessageDescriptor, depth int) any {
	if depth > 32 {
		return "[redacted]"
	}
	// Well-known dynamic JSON types may put private data in object keys, not just values.
	switch desc.FullName() {
	case "google.protobuf.Struct", "google.protobuf.Value", "google.protobuf.ListValue", "google.protobuf.Any":
		return "[redacted]"
	}
	switch v := value.(type) {
	case map[string]any:
		for key, child := range v {
			field := desc.Fields().ByJSONName(key)
			if field == nil {
				delete(v, key)
			} else if field.IsMap() {
				v[key] = "[redacted]"
			} else if field.IsList() {
				if values, ok := child.([]any); ok {
					for i, item := range values {
						if field.Message() != nil {
							values[i] = redactGRPCMessage(item, field.Message(), depth+1)
						} else {
							values[i] = "[redacted]"
						}
					}
				}
			} else if field.Message() != nil {
				v[key] = redactGRPCMessage(child, field.Message(), depth+1)
			} else {
				v[key] = "[redacted]"
			}
		}
		return v
	default:
		return "[redacted]"
	}
}
