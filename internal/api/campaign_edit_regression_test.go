package api

import (
	"context"
	"encoding/json"
	"errors"
	"ffuuzz/internal/model"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCampaignEditsRespectLifecycle(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	for _, state := range []model.CampaignStatus{model.CampaignCreated, model.CampaignStarting, model.CampaignRunning, model.CampaignStopping, model.CampaignStopped, model.CampaignFinished, model.CampaignFailed, "UNKNOWN"} {
		for _, add := range []bool{false, true} {
			name := string(state) + "/edit"
			if add {
				name = string(state) + "/add"
			}
			t.Run(name, func(t *testing.T) {
				writes := 0
				srv := newTestServer(t, func(cfg *testServerConfig) {
					cfg.Campaigns = &mockCampaignStore{
						getByIDFn: func(context.Context, string) (*model.Campaign, error) {
							return &model.Campaign{ID: id, Status: state}, nil
						},
						updateFn: func(_ context.Context, id string, edit model.CampaignEdit) error {
							writes++
							if id == "" || edit.Name == nil || *edit.Name != "updated" {
								t.Fatal(id, edit)
							}
							return nil
						},
						addRecordingsByFilterFn: func(_ context.Context, cid, scheme, host string, port int, prefix string) (int, error) {
							writes++
							if cid != id || host != "::1" || prefix != "/a_%" {
								t.Fatal(cid, host, prefix)
							}
							return 3, nil
						},
					}
				})
				path, body := "/api/v1/campaigns/"+id, `{"name":"updated"}`
				if add {
					path += "/recordings"
					body = `{"scheme":"http","host":"::1","port":80,"path_prefix":"/a_%"}`
				}
				req := httptest.NewRequest("POST", path, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				srv.router.ServeHTTP(w, req)
				want := 200
				if !state.CanEdit() {
					want = 409
					if !add && state == "UNKNOWN" {
						want = 422
					}
				}
				if w.Code != want || (writes == 1) != state.CanEdit() {
					t.Fatalf("status=%d writes=%d response=%s", w.Code, writes, w.Body.String())
				}
			})
		}
	}
}

func TestCampaignEditsMapAtomicStoreRejection(t *testing.T) {
	for _, add := range []bool{false, true} {
		for _, tc := range []struct {
			err    error
			status int
			code   string
		}{
			{model.ErrCampaignNotEditable, 409, "INVALID_STATE"},
			{model.ErrCampaignNotFound, 404, "NOT_FOUND"},
			{errors.New("private database detail"), 500, "UPDATE_FAILED"},
		} {
			srv := newTestServer(t, func(cfg *testServerConfig) {
				cfg.Campaigns = &mockCampaignStore{
					getByIDFn: func(_ context.Context, id string) (*model.Campaign, error) {
						return &model.Campaign{ID: id, Status: model.CampaignCreated}, nil
					},
					updateFn:                func(context.Context, string, model.CampaignEdit) error { return tc.err },
					addRecordingsByFilterFn: func(context.Context, string, string, string, int, string) (int, error) { return 0, tc.err },
				}
			})
			path, body := "/api/v1/campaigns/11111111-1111-1111-1111-111111111111", `{"name":"updated"}`
			code := tc.code
			if add {
				path += "/recordings"
				body = `{"scheme":"http","host":"::1","port":80}`
				if code == "INVALID_STATE" {
					code = "CAMPAIGN_ACTIVE"
				}
				if code == "UPDATE_FAILED" {
					code = "ADD_RECORDINGS_FAILED"
				}
			}
			req := httptest.NewRequest("POST", path, strings.NewReader(body))
			req.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			srv.router.ServeHTTP(w, req)
			var payload struct{ Error string }
			if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
				t.Fatal(err)
			}
			if w.Code != tc.status || payload.Error != code || strings.Contains(w.Body.String(), "private database") {
				t.Fatalf("add=%v %d %s", add, w.Code, w.Body.String())
			}
		}
	}
}

func TestCampaignCreationIPv6Origins(t *testing.T) {
	for _, quick := range []bool{false, true} {
		var saved model.Campaign
		srv := newTestServer(t, func(cfg *testServerConfig) {
			cfg.Recordings = &mockRecordingStore{getByIDFn: func(_ context.Context, id string, _ bool, _ int) (*model.RecordingSession, error) {
				return &model.RecordingSession{ID: id, Target: model.TargetInfo{Scheme: "https", Host: "2001:db8::1", Port: 8443}}, nil
			}}
			cfg.Campaigns = &mockCampaignStore{
				createFn: func(_ context.Context, c model.Campaign) error { saved = c; return nil },
				createWithFilterFn: func(_ context.Context, c model.Campaign, _, host string, _ int, _ string) (int, error) {
					saved = c
					if host != "2001:db8::1" {
						t.Fatal(host)
					}
					return 2, nil
				},
			}
		})
		path, body := "/api/v1/campaigns", `{"name":"ipv6","recording_ids":["aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"],"config":{"limits":{"workers":1,"rps":1,"max_tests":1,"req_timeout_ms":1000}}}`
		if quick {
			path += "/quick"
			body = `{"name":"ipv6","filter":{"scheme":"https","host":"2001:db8::1","port":8443}}`
		}
		req := httptest.NewRequest("POST", path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Idempotency-Key", t.Name())
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, req)
		done := pollCampaignReceipt(t, srv, decodeCampaignReceipt(t, w).ID)
		if done.Status != "COMPLETED" || saved.Config.Target.BaseURL != "https://[2001:db8::1]:8443" {
			t.Fatalf("quick=%v status=%d target=%q response=%s", quick, w.Code, saved.Config.Target.BaseURL, w.Body.String())
		}
	}
}

func TestCampaignEditKeepsUnspecifiedFields(t *testing.T) {
	for _, body := range []string{`{"name":""}`, `{"recording_ids":[]}`, `{"config":{"target":{"base_url":"https://[::1]:8443"},"limits":{"workers":2,"rps":5,"max_tests":10,"req_timeout_ms":1000}}}`} {
		var saved model.CampaignEdit
		srv := newTestServer(t, func(cfg *testServerConfig) {
			cfg.Campaigns = &mockCampaignStore{
				getByIDFn: func(_ context.Context, id string) (*model.Campaign, error) {
					return &model.Campaign{ID: id, Name: "original", Status: model.CampaignStopped, RecordingIDs: []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}, Config: model.CampaignConfig{Target: model.TargetURL{BaseURL: "https://old.test"}, Limits: model.CampaignLimits{Workers: 1, RPS: 1, MaxTests: 1, ReqTimeoutMs: 1000}}}, nil
				},
				updateFn: func(_ context.Context, _ string, edit model.CampaignEdit) error { saved = edit; return nil },
			}
		})
		req := httptest.NewRequest("POST", "/api/v1/campaigns/11111111-1111-1111-1111-111111111111", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.router.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("%s: %d %s", body, w.Code, w.Body.String())
		}
		if strings.Contains(body, "name") {
			if saved.Name == nil || *saved.Name != "" || saved.RecordingIDs != nil || saved.Config != nil {
				t.Fatal(saved)
			}
		} else if strings.Contains(body, "recording_ids") {
			if saved.Name != nil || saved.RecordingIDs == nil || len(*saved.RecordingIDs) != 0 || saved.Config != nil {
				t.Fatal(saved)
			}
			if strings.Contains(w.Body.String(), `"recording_ids"`) {
				t.Fatal(w.Body.String())
			}
		} else if saved.Name != nil || saved.RecordingIDs != nil || saved.Config == nil || saved.Config.Target.BaseURL != "https://[::1]:8443" || saved.Config.Limits.Workers != 2 {
			t.Fatal(saved)
		}
	}
}

func TestCampaignConfigRevisionRoundTrip(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	config := baseValidConfig()
	var supplied *string
	srv := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Campaigns = &mockCampaignStore{
			getByIDFn: func(context.Context, string) (*model.Campaign, error) {
				return &model.Campaign{ID: id, Status: model.CampaignCreated, Config: config}, nil
			},
			updateFn: func(_ context.Context, _ string, edit model.CampaignEdit) error {
				supplied = edit.ExpectedConfigRevision
				return model.ErrCampaignConfigChanged
			},
		}
	})
	path := "/api/v1/campaigns/" + id
	read := httptest.NewRecorder()
	srv.router.ServeHTTP(read, httptest.NewRequest("GET", path+"/config", nil))
	var view struct {
		Target         model.TargetURL `json:"target"`
		ConfigRevision string          `json:"config_revision"`
	}
	if err := json.Unmarshal(read.Body.Bytes(), &view); err != nil || read.Code != 200 || view.Target != config.Target || len(view.ConfigRevision) != 64 {
		t.Fatalf("config read: %d %s %v", read.Code, read.Body.String(), err)
	}
	body, err := json.Marshal(model.CampaignEdit{Config: &config, ExpectedConfigRevision: &view.ConfigRevision})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", path, strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	written := httptest.NewRecorder()
	srv.router.ServeHTTP(written, req)
	if written.Code != 409 || !strings.Contains(written.Body.String(), `"error":"CAMPAIGN_CONFIG_CHANGED"`) || supplied == nil || *supplied != view.ConfigRevision {
		t.Fatalf("config conflict: %d %s %v", written.Code, written.Body.String(), supplied)
	}
}

func TestCampaignRecordingRevisionRoundTrip(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	ids := []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}
	var supplied *string
	srv := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Recordings = &mockRecordingStore{}
		cfg.Campaigns = &mockCampaignStore{
			getByIDFn: func(context.Context, string) (*model.Campaign, error) {
				return &model.Campaign{ID: id, Status: model.CampaignCreated, RecordingIDs: ids}, nil
			},
			updateFn: func(_ context.Context, _ string, edit model.CampaignEdit) error {
				supplied = edit.ExpectedRecordingRevision
				return model.ErrCampaignRecordingsChanged
			},
		}
	})
	path := "/api/v1/campaigns/" + id
	read := httptest.NewRecorder()
	srv.router.ServeHTTP(read, httptest.NewRequest("GET", path, nil))
	var view struct {
		Revision string `json:"recording_revision"`
	}
	if err := json.Unmarshal(read.Body.Bytes(), &view); err != nil || read.Code != 200 || view.Revision != model.CampaignRecordingRevision(ids) {
		t.Fatalf("campaign read: %d %s %v", read.Code, read.Body.String(), err)
	}
	req := httptest.NewRequest("POST", path, strings.NewReader(`{"recording_ids":[],"expected_recording_revision":"`+view.Revision+`"}`))
	req.Header.Set("Content-Type", "application/json")
	written := httptest.NewRecorder()
	srv.router.ServeHTTP(written, req)
	if written.Code != 409 || !strings.Contains(written.Body.String(), `"error":"CAMPAIGN_RECORDINGS_CHANGED"`) || supplied == nil || *supplied != view.Revision {
		t.Fatalf("recording conflict: %d %s %v", written.Code, written.Body.String(), supplied)
	}
}
