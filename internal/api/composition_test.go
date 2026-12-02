package api

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"ffuuzz/internal/settings"
)

func TestServerRequiresInjectedOperations(t *testing.T) {
	if server, err := NewServer(ServerConfig{}); err == nil || server != nil {
		t.Fatal("API silently created a second application service")
	}
}

// REST uses the injected manager even when no separate transport fixture exists.
func TestCrawlUsesTheSharedOperationsService(t *testing.T) {
	id := "11111111-1111-1111-1111-111111111111"
	manager := &mockCrawlManager{job: &model.CrawlJob{ID: id, Status: model.CrawlRunning}, start: func(model.CrawlConfig) (*model.CrawlJob, error) {
		return &model.CrawlJob{ID: id, Status: model.CrawlQueued}, nil
	}}
	service := operations.NewEphemeral(operations.Config{Crawler: manager})
	defer func() { _ = service.Close(context.Background()) }()
	server := newTestServer(t, func(cfg *testServerConfig) { cfg.Operations = service })
	defer func() { _ = server.Shutdown(context.Background()) }()
	for _, request := range []struct {
		method, path, body string
		status             int
	}{
		{"POST", "/api/v1/crawl", `{"target_url":"https://example.test"}`, 202},
		{"GET", "/api/v1/crawl/" + id + "/status", "", 200},
		{"POST", "/api/v1/crawl/" + id + "/stop", "", 200},
	} {
		response := httptest.NewRecorder()
		req := httptest.NewRequest(request.method, request.path, strings.NewReader(request.body))
		req.Header.Set("Idempotency-Key", t.Name())
		server.router.ServeHTTP(response, req)
		if response.Code == 202 {
			if done := pollCampaignReceipt(t, server, decodeCampaignReceipt(t, response).ID); done.Status != "COMPLETED" {
				t.Fatal(done)
			}
		}
		if response.Code != request.status {
			t.Fatal("REST used a separate crawler dependency", response.Code, response.Body.String())
		}
	}
	if manager.stops != 1 {
		t.Fatal("stop was not routed through the shared manager")
	}
}

// Stopping HTTP must not cancel the shared service still used by another transport.
func TestServerDoesNotOwnInjectedOperations(t *testing.T) {
	service := operations.NewEphemeral(operations.Config{})
	defer func() { _ = service.Close(context.Background()) }()
	server, err := NewServer(ServerConfig{Operations: service, Settings: settings.New(".env", nil), Health: &mockHealthChecker{}})
	if err != nil {
		t.Fatal(err)
	}
	if server.campaignCommands != service || server.jobsOps != service {
		t.Fatal("API replaced the injected application service")
	}
	if err := server.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Submit(context.Background(), "still-open", "test", nil, func(context.Context) (string, error) { return "done", nil }); err != nil {
		t.Fatal("HTTP shutdown closed a caller-owned service", err)
	}
}

// The health endpoint is unconditional, so its dependency is required at startup.
func TestServerRequiresHealthChecker(t *testing.T) {
	service := operations.NewEphemeral(operations.Config{})
	defer func() { _ = service.Close(context.Background()) }()
	server, err := NewServer(ServerConfig{Operations: service, Settings: settings.New(".env", nil)})
	if server != nil || err == nil || !strings.Contains(err.Error(), "health") {
		t.Fatal("missing health accepted", server, err)
	}
}
