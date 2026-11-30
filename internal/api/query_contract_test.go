package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

func TestFindingQueryContracts(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	for _, scoped := range []bool{false, true} {
		name, path := "all", "/api/v1/findings"
		if scoped {
			name, path = "campaign", "/api/v1/campaigns/"+id+"/findings"
		}
		t.Run(name, func(t *testing.T) {
			calls := 0
			srv := newTestServer(t, func(cfg *testServerConfig) {
				cfg.Campaigns = &mockCampaignStore{getByIDFn: func(context.Context, string) (*model.Campaign, error) {
					return &model.Campaign{ID: id}, nil
				}}
				cfg.Findings = &mockFindingStore{listAllFn: func(_ context.Context, campaign, typ, status string, since *time.Time, limit, offset int) ([]model.Finding, error) {
					calls++
					if campaign != id || typ != "EMBEDDING_ANOMALY" || status != "CONFIRMED" || since == nil || since.Format(time.RFC3339) != "2026-01-02T03:04:05Z" || limit != 50 || offset != 7 {
						t.Fatalf("unexpected query: %s %s %s %v %d %d", campaign, typ, status, since, limit, offset)
					}
					return []model.Finding{{ID: id, MutationPayload: "private-value", Endpoint: "/a?token=private"}}, nil
				}}
			})
			w := httptest.NewRecorder()
			srv.router.ServeHTTP(w, httptest.NewRequest("GET", path+"?campaign_id="+id+"&type=EMBEDDING_ANOMALY&status=CONFIRMED&since=2026-01-02T03%3A04%3A05Z&limit=51&offset=7", nil))
			if w.Code != 200 || calls != 1 {
				t.Fatalf("%d %s calls=%d", w.Code, w.Body.String(), calls)
			}
			var rows []model.Finding
			if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
				t.Fatal(err)
			}
			if len(rows) != 1 || rows[0].MutationPayload != "private-value" || rows[0].Endpoint != "/a?token=private" {
				t.Fatalf("REST result changed: %+v", rows)
			}
		})
	}
}

func TestFindingQueryValidationOrderAndErrors(t *testing.T) {
	for _, tt := range []struct{ query, code, message string }{
		{"campaign_id=no&type=bad", "INVALID_CAMPAIGN_ID", "campaign_id must be a valid UUID"},
		{"type=bad&status=bad&since=no", "INVALID_TYPE", "type must be one of: ISOLATION_FOREST_ANOMALY, EMBEDDING_ANOMALY, TIMEOUT, SERVER_ERROR, LATENCY_REGRESSION, REGEX_MATCH, STATUS_CODE_CHANGE, RESPONSE_SIZE_CHANGE, HEADER_CHANGE, RESPONSE_DIFF, CONNECTION_ERROR, OPEN_REDIRECT, REFLECTION"},
		{"status=bad&since=no", "INVALID_STATUS", "status must be one of: UNCONFIRMED, CONFIRMED"},
		{"since=no", "INVALID_SINCE", "invalid since parameter: expected RFC3339 format"},
	} {
		t.Run(tt.code, func(t *testing.T) {
			srv := newTestServer(t, func(cfg *testServerConfig) {
				cfg.Findings = &mockFindingStore{listAllFn: func(context.Context, string, string, string, *time.Time, int, int) ([]model.Finding, error) {
					t.Fatal("invalid query reached storage")
					return nil, nil
				}}
			})
			w := httptest.NewRecorder()
			srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/findings?"+tt.query, nil))
			var body struct{ Error, Message string }
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != 400 || body.Error != tt.code || body.Message != tt.message {
				t.Fatalf("%d %+v", w.Code, body)
			}
		})
	}
	t.Run("missing campaign precedes filters", func(t *testing.T) {
		srv := newTestServer(t)
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/campaigns/11111111-1111-1111-1111-111111111111/findings?limit=-1&type=bad", nil))
		if w.Code != 404 {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	})
	t.Run("storage errors stay private", func(t *testing.T) {
		srv := newTestServer(t, func(cfg *testServerConfig) {
			cfg.Findings = &mockFindingStore{listAllFn: func(context.Context, string, string, string, *time.Time, int, int) ([]model.Finding, error) {
				return nil, errors.New("secret SQL")
			}}
		})
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, httptest.NewRequest("GET", "/api/v1/findings", nil))
		if w.Code != 500 || !strings.Contains(w.Body.String(), "LIST_FAILED") || strings.Contains(w.Body.String(), "secret SQL") {
			t.Fatalf("%d %s", w.Code, w.Body.String())
		}
	})
}

func TestRecordingFilterContracts(t *testing.T) {
	for _, path := range []string{"/api/v1/recordings", "/api/v1/recordings/export", "/api/v1/recordings/by-prefix"} {
		method := "GET"
		if strings.HasSuffix(path, "by-prefix") {
			method = "DELETE"
		}
		t.Run(method+" "+path, func(t *testing.T) {
			for _, tt := range []struct{ host, prefix, code string }{
				{"::1", `/a_%\`, ""},
				{strings.Repeat("h", 254), strings.Repeat("x", 2049), "INVALID_HOST"},
				{"::1", strings.Repeat("x", 2049), "INVALID_PATH_PREFIX"},
			} {
				calls := 0
				check := func(host, prefix string) {
					calls++
					if tt.code != "" {
						t.Fatal("invalid filter reached storage")
					}
					if host != "::1" || prefix != `/a_%\` {
						t.Fatalf("filter %q %q", host, prefix)
					}
				}
				srv := newTestServer(t, func(cfg *testServerConfig) {
					cfg.Recordings = &mockRecordingStore{
						listFn: func(_ context.Context, _, _ int, host, prefix string) ([]model.RecordingSession, error) {
							check(host, prefix)
							return nil, nil
						},
						listAllFn: func(_ context.Context, host, prefix string) ([]model.RecordingSession, error) {
							check(host, prefix)
							return nil, nil
						},
						deleteByPrefixFn: func(_ context.Context, scheme, host string, port int, prefix string) (int64, error) {
							check(host, prefix)
							if scheme != "http" || port != 80 {
								t.Fatal("origin changed")
							}
							return 0, nil
						},
					}
				})
				query := url.Values{"scheme": {"http"}, "host": {tt.host}, "port": {"80"}, "path_prefix": {tt.prefix}}
				w := httptest.NewRecorder()
				srv.router.ServeHTTP(w, httptest.NewRequest(method, path+"?"+query.Encode(), nil))
				if tt.code != "" {
					if w.Code != 400 || !strings.Contains(w.Body.String(), tt.code) || calls != 0 {
						t.Fatalf("%d %s calls=%d", w.Code, w.Body.String(), calls)
					}
				} else if w.Code >= 300 || calls != 1 {
					t.Fatalf("%d %s calls=%d", w.Code, w.Body.String(), calls)
				}
			}
		})
	}
}
