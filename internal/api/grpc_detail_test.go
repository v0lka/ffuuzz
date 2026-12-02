package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"github.com/google/uuid"
)

type detailAPIFlow struct {
	operations.GRPCFlow
	id string
}

func (f detailAPIFlow) Recording(context.Context, string) (*model.GRPCRecording, error) {
	return &model.GRPCRecording{ID: f.id, Exchange: model.GRPCExchange{Method: "/example.S/Call", StatusMessage: "PRIVATE_STATUS", RequestMetadata: map[string][][]byte{"authorization": {[]byte("PRIVATE_AUTH")}}}}, nil
}

// Raw inspection requires the same guarded REST boundary as replay and imports.
func TestGRPCDetailRESTExplicitRawAndOrigin(t *testing.T) {
	id := uuid.NewString()
	service := operations.NewEphemeral(operations.Config{GRPCFlow: detailAPIFlow{id: id}})
	t.Cleanup(func() { _ = service.Close(context.Background()) })
	s := newTestServer(t, func(cfg *testServerConfig) { cfg.Operations = service; cfg.Addr = "127.0.0.1:8081" })
	for _, tc := range []struct {
		query, origin string
		code          int
		raw           bool
	}{
		{"", "", 200, false}, {"?raw=true", "", 200, true}, {"?raw=1", "", 400, false}, {"?raw=true", "https://foreign.example", 403, false},
	} {
		req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8081/api/v1/grpc/recordings/"+id+"/detail"+tc.query, nil)
		req.RemoteAddr = "127.0.0.1:1234"
		if tc.origin != "" {
			req.Header.Set("Origin", tc.origin)
		}
		w := httptest.NewRecorder()
		s.httpServer.Handler.ServeHTTP(w, req)
		if w.Code != tc.code || strings.Contains(w.Body.String(), "PRIVATE_") != tc.raw {
			t.Fatal(tc, w.Code, w.Body.String())
		}
		if w.Code == 200 && w.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("private response cached")
		}
	}
}
