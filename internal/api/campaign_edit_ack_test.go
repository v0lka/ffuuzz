package api

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

func postCampaignEditACK(t *testing.T, srv *Server, id string, edit model.CampaignEdit) *httptest.ResponseRecorder {
	t.Helper()
	data, err := json.Marshal(edit)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("POST", "/api/v1/campaigns/"+id, strings.NewReader(string(data)))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	srv.router.ServeHTTP(response, request)
	return response
}

func TestCampaignEditAcknowledgesWrittenPrivateConfig(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	for _, action := range []string{"replace_hmac", "replace_confusion", "clear_keys"} {
		t.Run(action, func(t *testing.T) {
			original := baseValidConfig()
			original.Mutations.AuthHMACKey = "PRIVATE_OLD_HMAC"
			original.Mutations.AuthConfusionKey = "PRIVATE_OLD_CONFUSION"
			current := model.Campaign{ID: id, Name: "campaign", Status: model.CampaignCreated, Config: original}
			var committed model.CampaignConfig
			reads := 0
			srv := newTestServer(t, func(cfg *testServerConfig) {
				cfg.Campaigns = &mockCampaignStore{
					getByIDFn: func(context.Context, string) (*model.Campaign, error) {
						reads++
						copy := current
						return &copy, nil
					},
					updateFn: func(_ context.Context, _ string, edit model.CampaignEdit) error {
						if edit.Config == nil {
							t.Fatal("config edit did not reach storage")
						}
						committed = *edit.Config
						current.Config = committed
						return nil
					},
				}
			})
			input := original
			input.Limits.EndpointWeights = []model.EndpointWeightOverride{{Method: "get", Path: "/api/users/123", Weight: 1}}
			input.Mutations.AuthHMACKey, input.Mutations.AuthConfusionKey = model.MaskedSecretValue, model.MaskedSecretValue
			switch action {
			case "replace_hmac":
				input.Mutations.AuthHMACKey = "PRIVATE_NEW_HMAC"
			case "replace_confusion":
				input.Mutations.AuthConfusionKey = "PRIVATE_NEW_CONFUSION"
			case "clear_keys":
				input.Mutations.AuthHMACKey, input.Mutations.AuthConfusionKey = "", ""
			}
			response := postCampaignEditACK(t, srv, id, model.CampaignEdit{Config: &input})
			var acknowledgement struct {
				ID             string `json:"id"`
				ConfigRevision string `json:"config_revision"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &acknowledgement); err != nil || response.Code != 200 {
				t.Fatal("config edit failed", response.Code, response.Body.String(), err)
			}
			expected, err := committed.Revision()
			if err != nil || acknowledgement.ID != id || acknowledgement.ConfigRevision != expected {
				t.Fatal("ACK revision does not identify the committed private config", acknowledgement, expected, err)
			}
			if reads != 1 || strings.Contains(response.Body.String(), "PRIVATE_") || strings.Contains(response.Body.String(), `"mutations"`) {
				t.Fatal("ACK reread state or exposed private configuration", reads, response.Body.String())
			}
			weight := committed.Limits.EndpointWeights[0]
			if weight.Method != "GET" || weight.Path != "/api/users/{_}" {
				t.Fatal("ACK bypassed server config normalization", weight)
			}

			read := httptest.NewRecorder()
			srv.router.ServeHTTP(read, httptest.NewRequest("GET", "/api/v1/campaigns/"+id+"/config", nil))
			var public struct {
				ConfigRevision string               `json:"config_revision"`
				Mutations      model.MutationConfig `json:"mutations"`
			}
			if err := json.Unmarshal(read.Body.Bytes(), &public); err != nil || read.Code != 200 || public.ConfigRevision != expected || strings.Contains(read.Body.String(), "PRIVATE_") {
				t.Fatal("config read lost its private revision or redaction", read.Code, read.Body.String(), err)
			}
			if action == "clear_keys" {
				if strings.Contains(read.Body.String(), `"auth_hmac_key"`) || strings.Contains(read.Body.String(), `"auth_confusion_key"`) {
					t.Fatal("cleared keys were not omitted", read.Body.String())
				}
			} else if public.Mutations.AuthHMACKey != model.MaskedSecretValue || public.Mutations.AuthConfusionKey != model.MaskedSecretValue {
				t.Fatal("config read did not mask both retained keys")
			}
		})
	}
}

func TestCampaignEditACKDoesNotAdoptLaterPrivateWrite(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	config := baseValidConfig()
	config.Mutations.AuthHMACKey = "PRIVATE_INITIAL"
	current := model.Campaign{ID: id, Name: "campaign", Status: model.CampaignCreated, Config: config}
	var committedRevision string
	writes := 0
	srv := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Campaigns = &mockCampaignStore{
			getByIDFn: func(context.Context, string) (*model.Campaign, error) {
				copy := current
				return &copy, nil
			},
			updateFn: func(_ context.Context, _ string, edit model.CampaignEdit) error {
				writes++
				present, _ := current.Config.Revision()
				if edit.ExpectedConfigRevision != nil && *edit.ExpectedConfigRevision != present {
					return model.ErrCampaignConfigChanged
				}
				current.Config = *edit.Config
				committedRevision, _ = current.Config.Revision()
				// Another writer changes only a secret after this commit and before
				// the REST acknowledgement is projected. Its masked view is identical.
				current.Config.Mutations.AuthHMACKey = "PRIVATE_LATER_WRITE"
				return nil
			},
		}
	})
	config.Mutations.AuthHMACKey = "PRIVATE_THIS_WRITE"
	response := postCampaignEditACK(t, srv, id, model.CampaignEdit{Config: &config})
	var acknowledgement struct {
		ConfigRevision string `json:"config_revision"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &acknowledgement); err != nil || response.Code != 200 || acknowledgement.ConfigRevision != committedRevision {
		t.Fatal("ACK adopted a later writer's revision", response.Code, acknowledgement, committedRevision, err)
	}
	read := httptest.NewRecorder()
	srv.router.ServeHTTP(read, httptest.NewRequest("GET", "/api/v1/campaigns/"+id+"/config", nil))
	var latest model.CampaignConfig
	if err := json.Unmarshal(read.Body.Bytes(), &latest); err != nil || read.Code != 200 || latest.Mutations.AuthHMACKey != model.MaskedSecretValue {
		t.Fatal("fixture did not produce a later invisible private change", read.Code, err)
	}
	var latestMetadata struct {
		ConfigRevision string `json:"config_revision"`
	}
	if err := json.Unmarshal(read.Body.Bytes(), &latestMetadata); err != nil || len(latestMetadata.ConfigRevision) != 64 || latestMetadata.ConfigRevision == committedRevision {
		t.Fatal("later private write did not have its own read revision", latestMetadata, err)
	}
	latest.Limits.RPS++
	second := postCampaignEditACK(t, srv, id, model.CampaignEdit{Config: &latest, ExpectedConfigRevision: &acknowledgement.ConfigRevision})
	if second.Code != 409 || !strings.Contains(second.Body.String(), "CAMPAIGN_CONFIG_CHANGED") || writes != 2 {
		t.Fatal("a later private write did not conflict with the acknowledged revision", second.Code, second.Body.String(), writes)
	}
}

func TestCampaignConfigACKRevisionIsOmittedFromOtherViews(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	current := model.Campaign{ID: id, Name: "campaign", Status: model.CampaignCreated, Config: baseValidConfig()}
	srv := newTestServer(t, func(cfg *testServerConfig) {
		cfg.Campaigns = &mockCampaignStore{
			getByIDFn: func(context.Context, string) (*model.Campaign, error) {
				copy := current
				return &copy, nil
			},
			listFn: func(context.Context, string, int, int) ([]model.Campaign, error) {
				return []model.Campaign{current}, nil
			},
			updateFn: func(_ context.Context, _ string, edit model.CampaignEdit) error {
				current.Name = *edit.Name
				return nil
			},
		}
	})
	name := "renamed"
	response := postCampaignEditACK(t, srv, id, model.CampaignEdit{Name: &name})
	if response.Code != 200 || strings.Contains(response.Body.String(), `"config_revision"`) {
		t.Fatal("name-only acknowledgement supplied a config revision", response.Code, response.Body.String())
	}
	for _, path := range []string{"/api/v1/campaigns/" + id, "/api/v1/campaigns"} {
		read := httptest.NewRecorder()
		srv.router.ServeHTTP(read, httptest.NewRequest("GET", path, nil))
		if read.Code != 200 || strings.Contains(read.Body.String(), `"config_revision"`) {
			t.Fatal("ordinary campaign view gained an ACK-only revision", path, read.Code, read.Body.String())
		}
	}
}
