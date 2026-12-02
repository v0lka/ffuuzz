package triage_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
	"ffuuzz/internal/replayer"
	"ffuuzz/internal/triage"
	"github.com/rs/zerolog"
)

type extractionPolicyTransport func(*http.Request) (*http.Response, error)

func (f extractionPolicyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

// Role selection belongs to policy identity; refreshed credential values do not.
func TestSignatureExtractionPolicySeparatesRolesWithStableFreshValues(t *testing.T) {
	for _, sequence := range []bool{false, true} {
		t.Run(map[bool]string{false: "ordinary", true: "sequence"}[sequence], func(t *testing.T) {
			session := model.RecordingSession{ID: "same-recording", Entries: []model.Exchange{
				{RequestID: "login", Request: model.RequestData{Method: "POST", Path: "/session"}},
				{RequestID: "target", Request: model.RequestData{Method: "POST", Path: "/target", Headers: map[string][]string{"Authorization": {"Bearer {{token}}"}}, BodyB64: base64.StdEncoding.EncodeToString([]byte(`{"value":"probe"}`))}},
			}}
			original := model.CloneExchange(session.Entries[1])
			var wire []string
			generation := 0
			client := &http.Client{Transport: extractionPolicyTransport(func(request *http.Request) (*http.Response, error) {
				status, body := 500, "same error"
				if request.URL.Path == "/session" {
					generation++
					status = 200
					body = fmt.Sprintf(`{"admin_token":"admin-%d","user_token":"user-%d"}`, generation, generation)
				} else {
					wire = append(wire, request.Header.Get("Authorization"))
				}
				return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
			})}
			replay := replayer.New(client, zerolog.Nop())
			admin := model.ResponseExtractionRule{Name: "token", Source: "body", Regex: `"admin_token":"([^"]+)"`}
			user := model.ResponseExtractionRule{Name: "token", Source: "body", Regex: `"user_token":"([^"]+)"`}
			policies := [][]model.ResponseExtractionRule{{admin}, {admin}, {user}, {admin, user}, {user, admin}}
			signatures := make([]string, 0, len(policies))
			for _, rules := range policies {
				results, err := replay.ReplayIsolatedSession(context.Background(), session, "http://target.test", time.Second, rules)
				if err != nil || len(results) != 2 || results[1].Err != nil {
					model.ReleaseExchangeResults(results)
					t.Fatal("isolated replay failed", err)
				}
				result := results[1]
				hit := anomaly.AnomalyHit{Type: model.FindingServerError, Method: "POST", Endpoint: "/target", HitExchangeIndex: 1,
					Exchange: result.Exchange, RequestBeforeReplay: result.RequestBeforeReplay, SignaturePrefix: session.Entries[:1],
					SignatureExtractionRules: rules, Details: model.FindingDetails{HTTPStatus: 500}}
				if sequence {
					// Exercise the sequence signature branch over the same generated control.
					hit.ControlSession = &session
					hit.SequenceCriterion = &model.SequenceCriterion{Operator: "replay_cleanup", ControlIndex: 1, Order: []int{0, 1}}
				}
				signatures = append(signatures, triage.NewTriager().Signature(hit))
				if result.Exchange.Request.Headers["Authorization"][0] != wire[len(wire)-1] {
					t.Fatal("signature processing changed actual evidence")
				}
				model.ReleaseExchangeResults(results)
			}
			if !reflect.DeepEqual(wire, []string{"Bearer admin-1", "Bearer admin-2", "Bearer user-3", "Bearer user-4", "Bearer admin-5"}) {
				t.Fatal("replay did not select and refresh the expected roles", wire)
			}
			if signatures[0] != signatures[1] || signatures[0] == signatures[2] || signatures[3] == signatures[4] {
				t.Fatal("signature lost rule identity, rule order or fresh-value stability", signatures)
			}
			if !reflect.DeepEqual(session.Entries[1], original) {
				t.Fatal("deduplication changed the generated input")
			}
		})
	}
}

// Policy inputs remain private, and an absent policy keeps existing signatures.
func TestSignatureExtractionPolicyPrivacyAndEmptyCompatibility(t *testing.T) {
	for _, sequence := range []bool{false, true} {
		hit := anomaly.AnomalyHit{Type: model.FindingServerError, Method: "POST", Endpoint: "/target", Exchange: model.Exchange{Request: model.RequestData{Method: "POST", Path: "/target"}}, Details: model.FindingDetails{HTTPStatus: 500}}
		if sequence {
			hit.ControlSession = &model.RecordingSession{Entries: []model.Exchange{hit.Exchange}}
			hit.SequenceCriterion = &model.SequenceCriterion{Operator: "replay_cleanup", ControlIndex: 0, Order: []int{0}}
		}
		triager := triage.NewTriager()
		before := triager.Signature(hit)
		hit.SignatureExtractionRules = []model.ResponseExtractionRule{}
		if triager.Signature(hit) != before {
			t.Fatal("empty extraction policy changed a legacy signature")
		}
		hit.SignatureExtractionRules = []model.ResponseExtractionRule{{Name: "PRIVATE_RULE_NAME", Source: "header", Header: "PRIVATE_HEADER", Regex: "PRIVATE_REGEX"}}
		signature := triager.Signature(hit)
		if signature == before || !strings.Contains(signature, "|extraction:v1|") || strings.Contains(signature, "PRIVATE_") {
			t.Fatal("extraction-policy identity was absent or disclosed raw data")
		}
		encoded, err := json.Marshal(hit)
		if err != nil || strings.Contains(string(encoded), "PRIVATE_") || strings.Contains(string(encoded), "SignatureExtractionRules") {
			t.Fatal("private extraction policy was serialized", err)
		}
	}
}
