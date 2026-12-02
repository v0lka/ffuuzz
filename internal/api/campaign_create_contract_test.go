package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

func TestCampaignCreationContracts(t *testing.T) {
	for _, quick := range []bool{false, true} {
		t.Run(map[bool]string{true: "quick", false: "explicit"}[quick], func(t *testing.T) {
			reads, writes, filtered := 0, 0, 0
			var saved model.Campaign
			srv := newTestServer(t, func(cfg *testServerConfig) {
				cfg.Recordings = &mockRecordingStore{getByIDFn: func(_ context.Context, id string, entries bool, max int) (*model.RecordingSession, error) {
					reads++
					if entries || max != 0 {
						t.Fatal("creation loaded recording bodies")
					}
					return &model.RecordingSession{ID: id, Target: model.TargetInfo{Scheme: "https", Host: "::1", Port: 8443}}, nil
				}}
				cfg.Campaigns = &mockCampaignStore{
					getByIDFn: func(context.Context, string) (*model.Campaign, error) { return &saved, nil },
					createFn:  func(_ context.Context, c model.Campaign) error { writes++; saved = c; return nil },
					createWithFilterFn: func(_ context.Context, c model.Campaign, scheme, host string, port int, prefix string) (int, error) {
						filtered++
						saved = c
						if scheme != "https" || host != "::1" || port != 8443 || prefix != `/a_%\` {
							t.Fatal(scheme, host, port, prefix)
						}
						return 3, nil
					},
				}
			})
			path, body := "/api/v1/campaigns", `{"name":"kept name","recording_ids":["bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb","aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"],"config":{"limits":{"workers":2,"rps":7,"max_tests":23,"req_timeout_ms":4567},"mutations":{"intensity":0.2},"triage":{"confirm_runs":1}}}`
			if quick {
				path += "/quick"
				body = `{"name":"kept name","filter":{"scheme":"https","host":"::1","port":8443,"path_prefix":"/a_%\\"}}`
			}
			before := time.Now()
			req := httptest.NewRequest("POST", path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", t.Name())
			w := httptest.NewRecorder()
			srv.router.ServeHTTP(w, req)
			if w.Code != 202 {
				t.Fatalf("status=%d response=%s", w.Code, w.Body.String())
			}
			done := pollCampaignReceipt(t, srv, decodeCampaignReceipt(t, w).ID)
			if done.Status != "COMPLETED" {
				t.Fatal(done)
			}
			if _, err := uuid.Parse(saved.ID); err != nil {
				t.Fatal(err)
			}
			if saved.Name != "kept name" || saved.Status != model.CampaignCreated || saved.CreatedAt.Before(before) || !saved.CreatedAt.Equal(saved.UpdatedAt) {
				t.Fatalf("creation metadata changed: %+v", saved)
			}
			var response map[string]json.RawMessage
			if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
			var responseID string
			if err := json.Unmarshal(response["resource_id"], &responseID); err != nil || responseID != saved.ID {
				t.Fatal(responseID, err)
			}
			if _, ok := response["config"]; ok {
				t.Fatal("campaign response exposed config")
			}
			if quick {
				if reads != 0 || writes != 0 || filtered != 1 {
					t.Fatal(reads, writes, filtered)
				}
				if _, ok := response["recording_ids"]; ok {
					t.Fatal("quick response must omit unloaded recording IDs")
				}
				want := model.CampaignConfig{
					Target:    model.TargetURL{BaseURL: "https://[::1]:8443"},
					Limits:    model.CampaignLimits{Workers: 8, RPS: 50, MaxTests: 10000, ReqTimeoutMs: 3000},
					Mutations: model.MutationConfig{PathQuery: true, Headers: true, JSONBody: true, Params: true, Intensity: 0.6},
					Anomaly:   model.AnomalyConfig{Detect5xx: true, LatencyMultiplier: 3},
					Triage:    model.TriageConfig{ConfirmRuns: 3, EnableMinimization: true},
				}
				if !reflect.DeepEqual(saved.Config, want) {
					t.Fatalf("quick defaults changed: %+v", saved.Config)
				}
			} else {
				if reads != 2 || writes != 1 || filtered != 0 {
					t.Fatal(reads, writes, filtered)
				}
				if _, ok := response["progress"]; ok {
					t.Fatal("explicit response acquired quick progress")
				}
				if !reflect.DeepEqual(saved.RecordingIDs, []string{"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}) {
					t.Fatal(saved.RecordingIDs)
				}
				if saved.Config.Target.BaseURL != "https://[::1]:8443" || saved.Config.Limits.Workers != 2 || saved.Config.Limits.RPS != 7 || saved.Config.Limits.MaxTests != 23 || saved.Config.Limits.ReqTimeoutMs != 4567 || saved.Config.Mutations.Intensity != 0.2 || saved.Config.Triage.ConfirmRuns != 1 {
					t.Fatal(saved.Config)
				}
			}
			// The separate config endpoint must return exactly what was persisted.
			cfgReq := httptest.NewRequest("GET", "/api/v1/campaigns/"+saved.ID+"/config", nil)
			cfgResponse := httptest.NewRecorder()
			srv.router.ServeHTTP(cfgResponse, cfgReq)
			var config model.CampaignConfig
			if err := json.Unmarshal(cfgResponse.Body.Bytes(), &config); err != nil || cfgResponse.Code != 200 || !reflect.DeepEqual(config, saved.Config) {
				t.Fatalf("saved config unavailable: %d %s %v", cfgResponse.Code, cfgResponse.Body.String(), err)
			}
		})
	}
}

func TestQuickCampaignCreationValidationContract(t *testing.T) {
	for _, tc := range []struct{ name, body, code string }{
		{"missing_name", `{"filter":{"scheme":"http","host":"target.test","port":80}}`, "INVALID_BODY"},
		{"missing_filter", `{"name":"test"}`, "INVALID_BODY"},
		{"missing_host", `{"name":"test","filter":{"scheme":"http","port":80}}`, "INVALID_BODY"},
		{"missing_port", `{"name":"test","filter":{"scheme":"http","host":"target.test"}}`, "INVALID_BODY"},
		{"name_first", `{"name":"` + strings.Repeat("я", 128) + `","filter":{"scheme":"ftp","host":"target.test","port":-1}}`, "NAME_TOO_LONG"},
		{"scheme_first", `{"name":"test","filter":{"scheme":"ftp","host":"target.test","port":-1}}`, "INVALID_SCHEME"},
		{"port", `{"name":"test","filter":{"scheme":"http","host":"target.test","port":65536}}`, "INVALID_PORT"},
		{"host", `{"name":"test","filter":{"scheme":"http","host":"` + strings.Repeat("a", 254) + `","port":80}}`, "INVALID_HOST"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writes := 0
			srv := newTestServer(t, func(cfg *testServerConfig) {
				cfg.Campaigns = &mockCampaignStore{createWithFilterFn: func(context.Context, model.Campaign, string, string, int, string) (int, error) {
					writes++
					return 1, nil
				}}
			})
			req := httptest.NewRequest("POST", "/api/v1/campaigns/quick", strings.NewReader(tc.body))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", t.Name())
			w := httptest.NewRecorder()
			srv.router.ServeHTTP(w, req)
			var payload struct{ Error, Message, RequestID string }
			var raw map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
				t.Fatal(err)
			}
			payload.Error = raw["error"]
			payload.Message = raw["message"]
			payload.RequestID = raw["request_id"]
			if w.Code != 400 || payload.Error != tc.code || payload.Message == "" || payload.RequestID == "" || writes != 0 {
				t.Fatalf("status=%d writes=%d response=%s", w.Code, writes, w.Body.String())
			}
		})
	}
}

func TestQuickCampaignCreationStorageErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		code string
	}{
		{"no_match", model.ErrNoMatchingRecordings, "NO_RECORDINGS"},
		{"wrapped_no_match", fmt.Errorf("select seeds: %w", model.ErrNoMatchingRecordings), "NO_RECORDINGS"},
		{"unavailable", errors.New("private SQL detail"), "CREATE_FAILED"},
		{"misleading_message", errors.New("no recordings match the filter"), "CREATE_FAILED"},
		{"quota", model.ErrStorageLimit, "STORAGE_LIMIT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := newTestServer(t, func(cfg *testServerConfig) {
				cfg.Campaigns = &mockCampaignStore{createWithFilterFn: func(context.Context, model.Campaign, string, string, int, string) (int, error) { return 0, tc.err }}
			})
			req := httptest.NewRequest("POST", "/api/v1/campaigns/quick", strings.NewReader(`{"name":"test","filter":{"scheme":"https","host":"target.test","port":443}}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Idempotency-Key", t.Name())
			w := httptest.NewRecorder()
			srv.router.ServeHTTP(w, req)
			done := pollCampaignReceipt(t, srv, decodeCampaignReceipt(t, w).ID)
			if done.Status != "FAILED" || done.ErrorCode != tc.code || strings.Contains(w.Body.String(), "private SQL") {
				t.Fatalf("%d %s", w.Code, w.Body.String())
			}
		})
	}
}
