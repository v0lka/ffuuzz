// Package grpcreplay executes bounded native RPCs from persisted descriptors.
package grpcreplay

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"net"
	"net/url"
	"strconv"
	"strings"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"

	"ffuuzz/internal/model"
)

const (
	MaxMessageBytes     = 1 << 20
	MaxRequestJSONBytes = 256 << 10
	MaxMetadataBytes    = 16 << 10
	MaxHeaderBytes      = 32 << 10
)

var (
	ErrInvalid     = model.ErrGRPCInput
	ErrSchema      = model.ErrGRPCSchema
	ErrStreaming   = model.ErrGRPCStreaming
	ErrLimit       = model.ErrGRPCLimit
	ErrTLS         = model.ErrGRPCTLS
	ErrUnavailable = model.ErrGRPCUnavailable
)

type prepared struct {
	address  string
	tls      *tls.Config
	payload  []byte
	method   protoreflect.MethodDescriptor
	payloads [][]byte
}

// Validate cheap budgets before schema loading, parsing, or accepting a job.
func Validate(in model.GRPCReplayInput) error {
	if in.MaxMessages < 0 || in.MaxMessages > 32 || in.MaxTotalBytes < 0 || in.MaxTotalBytes > 4<<20 || len(in.Messages) > 32 {
		return ErrLimit
	}
	if !in.Stream && (in.Messages != nil || in.MaxMessages != 0 || in.MaxTotalBytes != 0) {
		return ErrInvalid
	}
	if in.Messages != nil && (in.RequestJSON != "" || in.PayloadB64 != nil) {
		return ErrInvalid
	}
	for _, m := range in.Messages {
		if len(m.RequestJSON) > MaxRequestJSONBytes || (m.PayloadB64 != nil && len(*m.PayloadB64) > base64.StdEncoding.EncodedLen(MaxMessageBytes)) {
			return ErrLimit
		}
		if m.RequestJSON != "" && m.PayloadB64 != nil {
			return ErrInvalid
		}
	}
	if in.TimeoutMs < 0 || in.TimeoutMs > 30000 || in.MaxResponseBytes < 0 || in.MaxResponseBytes > MaxMessageBytes {
		return ErrLimit
	}
	if len(in.RequestJSON) > MaxRequestJSONBytes || len(in.Metadata) > 64 {
		return ErrLimit
	}
	if len(in.TLS.RootCAPEM) > 32<<10 || len(in.TLS.ClientCertPEM) > 32<<10 || len(in.TLS.ClientKeyPEM) > 16<<10 {
		return ErrLimit
	}
	if in.RequestJSON != "" && in.PayloadB64 != nil {
		return ErrInvalid
	}
	if in.PayloadB64 != nil && len(*in.PayloadB64) > base64.StdEncoding.EncodedLen(MaxMessageBytes) {
		return ErrLimit
	}
	if !validMethod(in.Method) {
		return ErrInvalid
	}
	if _, _, err := target(in.TargetURL); err != nil {
		return err
	}
	total := 0
	for name, values := range in.Metadata {
		if len(name) == 0 || len(name) > 128 || name != strings.ToLower(name) || strings.HasPrefix(name, "grpc-") || strings.HasPrefix(name, ":") {
			return ErrInvalid
		}
		switch name {
		case "content-type", "content-length", "te", "connection", "host", "user-agent", "proxy-authorization", "keep-alive", "upgrade", "transfer-encoding":
			return ErrInvalid
		}
		for _, c := range []byte(name) {
			if metadataByte(c) {
				continue
			}
			return ErrInvalid
		}
		if len(values) == 0 || len(values) > 16 {
			return ErrLimit
		}
		for _, value := range values {
			total += len(name) + len(value)
			if total > MaxMetadataBytes {
				return ErrLimit
			}
			if strings.HasSuffix(name, "-bin") {
				if _, err := base64.StdEncoding.DecodeString(value); err != nil {
					return ErrInvalid
				}
			} else {
				for _, c := range []byte(value) {
					if c < 32 || c > 126 {
						return ErrInvalid
					}
				}
			}
		}
	}
	return nil
}

func metadataByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.'
}

func validMethod(method string) bool {
	if len(method) < 4 || len(method) > 512 || method[0] != '/' {
		return false
	}
	parts := strings.Split(method[1:], "/")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return false
	}
	for _, s := range parts {
		for _, c := range []byte(s) {
			if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '.' {
				continue
			}
			return false
		}
	}
	return true
}

// A fixed TCP destination prevents URI resolvers, proxies and server redirection.
func target(raw string) (string, bool, error) {
	if len(raw) > 2048 || strings.ContainsAny(raw, "\r\n\t\\%") {
		return "", false, ErrInvalid
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque != "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawFragment != "" || u.RawPath != "" || u.Path != "" && u.Path != "/" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false, ErrInvalid
	}
	host := u.Hostname()
	if host == "" || len(host) > 253 {
		return "", false, ErrInvalid
	}
	if net.ParseIP(host) == nil {
		for _, label := range strings.Split(strings.TrimSuffix(host, "."), ".") {
			if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
				return "", false, ErrInvalid
			}
			for _, c := range []byte(label) {
				if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' {
					continue
				}
				return "", false, ErrInvalid
			}
		}
	}
	port := u.Port()
	if port == "" {
		port = "80"
		if u.Scheme == "https" {
			port = "443"
		}
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < 1 || n > 65535 {
		return "", false, ErrInvalid
	}
	// Reject malformed authority syntax such as an empty explicit port.
	want := host
	if strings.Contains(host, ":") {
		want = "[" + host + "]"
	}
	if u.Host != want && u.Host != want+":"+port {
		return "", false, ErrInvalid
	}
	return net.JoinHostPort(host, port), u.Scheme == "https", nil
}

// Preparation is entirely local and finishes before acquiring a traffic permit.
func prepare(ctx context.Context, schema *model.GRPCSchema, in model.GRPCReplayInput) (*prepared, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := Validate(in); err != nil {
		return nil, err
	}
	if schema == nil || schema.ID != in.SchemaID || len(schema.DescriptorSet) == 0 || len(schema.DescriptorSet) > 2<<20 {
		return nil, ErrSchema
	}
	var set descriptorpb.FileDescriptorSet
	if err := (proto.UnmarshalOptions{RecursionLimit: 256}).Unmarshal(schema.DescriptorSet, &set); err != nil || len(set.File) > 64 {
		return nil, ErrSchema
	}
	files, err := protodesc.NewFiles(&set)
	if err != nil {
		return nil, ErrSchema
	}
	parts := strings.Split(in.Method[1:], "/")
	d, err := files.FindDescriptorByName(protoreflect.FullName(parts[0]))
	if err != nil {
		return nil, ErrSchema
	}
	service, ok := d.(protoreflect.ServiceDescriptor)
	if !ok {
		return nil, ErrSchema
	}
	method := service.Methods().ByName(protoreflect.Name(parts[1]))
	if method == nil {
		return nil, ErrSchema
	}
	if !in.Stream && (method.IsStreamingClient() || method.IsStreamingServer()) {
		return nil, ErrStreaming
	}
	p := &prepared{method: method}
	p.address, ok, err = target(in.TargetURL)
	if err != nil {
		return nil, err
	}
	p.tls, err = prepareTLS(ok, in.TLS)
	if err != nil {
		return nil, err
	}
	inputs := in.Messages
	if inputs == nil {
		inputs = []model.GRPCMessageInput{{RequestJSON: in.RequestJSON, PayloadB64: in.PayloadB64}}
	}
	if !method.IsStreamingClient() && len(inputs) != 1 {
		return nil, ErrInvalid
	}
	total := 0
	for _, input := range inputs {
		var payload []byte
		if input.PayloadB64 != nil {
			payload, err = base64.StdEncoding.DecodeString(*input.PayloadB64)
			if err != nil {
				return nil, ErrInvalid
			}
		} else {
			raw := input.RequestJSON
			if raw == "" {
				raw = "{}"
			}
			message := dynamicpb.NewMessage(method.Input())
			if err := (protojson.UnmarshalOptions{Resolver: dynamicpb.NewTypes(files), RecursionLimit: 64}).Unmarshal([]byte(raw), message); err != nil {
				return nil, ErrInvalid
			}
			payload, err = (proto.MarshalOptions{Deterministic: true}).Marshal(message)
			if err != nil {
				return nil, ErrInvalid
			}
		}
		total += len(payload)
		if len(payload) > MaxMessageBytes || total > 4<<20 {
			return nil, ErrLimit
		}
		p.payloads = append(p.payloads, payload)
	}
	if len(p.payloads) > 0 {
		p.payload = p.payloads[0]
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return p, nil
}

func prepareTLS(secure bool, in model.GRPCReplayTLS) (*tls.Config, error) {
	if !secure {
		if in.RootCAPEM != "" || in.ClientCertPEM != "" || in.ClientKeyPEM != "" {
			return nil, ErrTLS
		}
		return nil, nil
	}
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if in.RootCAPEM != "" {
		roots, err := x509.SystemCertPool()
		if err != nil {
			roots = x509.NewCertPool()
		}
		if !roots.AppendCertsFromPEM([]byte(in.RootCAPEM)) {
			return nil, ErrTLS
		}
		cfg.RootCAs = roots
	}
	if in.ClientCertPEM != "" || in.ClientKeyPEM != "" {
		cert, err := tls.X509KeyPair([]byte(in.ClientCertPEM), []byte(in.ClientKeyPEM))
		if err != nil {
			return nil, ErrTLS
		}
		cfg.Certificates = []tls.Certificate{cert}
	}
	return cfg, nil
}
