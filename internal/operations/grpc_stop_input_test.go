package operations

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

func TestGRPCStopActionDecodesOnlyStringKeys(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		want       GRPCStopAction
	}{
		{"path supplied by REST", `{}`, GRPCStopAction{}},
		{"surrounding whitespace", "  { } \n\t", GRPCStopAction{}},
		{"omitted key", `{"id":"` + grpcStopCampaignID + `"}`, GRPCStopAction{ID: grpcStopCampaignID}},
		{"empty key", `{"id":"` + grpcStopCampaignID + `","request_key":""}`, GRPCStopAction{ID: grpcStopCampaignID}},
		{"legacy key and TLS", `{"request_key":"legacy","id":"` + grpcStopCampaignID + `","tls":{"root_ca_pem":"root","client_cert_pem":"cert","client_key_pem":"key"}}`, GRPCStopAction{RequestKey: "legacy", ID: grpcStopCampaignID, TLS: model.GRPCReplayTLS{RootCAPEM: "root", ClientCertPEM: "cert", ClientKeyPEM: "key"}}},
		{"legacy empty TLS", `{"request_key":"legacy","id":"` + grpcStopCampaignID + `","tls":{}}`, GRPCStopAction{RequestKey: "legacy", ID: grpcStopCampaignID}},
		{"legacy null TLS", `{"request_key":"legacy","id":"` + grpcStopCampaignID + `","tls":null}`, GRPCStopAction{RequestKey: "legacy", ID: grpcStopCampaignID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got GRPCStopAction
			if err := json.Unmarshal([]byte(tc.body), &got); err != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatal("valid stop input changed", got, err)
			}
		})
	}
}

// Test the custom entry point directly as well: it must reject trailing objects
// and leave the receiver unchanged when decoding fails partway through a value.
func TestGRPCStopActionRejectsNullTypesAndUnknownFields(t *testing.T) {
	for _, body := range []string{
		`{"request_key":null}`, `{"request_key":123}`, `{"request_key":true}`,
		`{"request_key":false}`, `{"request_key":[]}`, `{"request_key":{}}`,
		`{"request_key":"ok","PRIVATE_FIELD":"PRIVATE_VALUE"}`,
		`{"request_key":"ok","tls":{"PRIVATE_FIELD":"PRIVATE_VALUE"}}`,
		`{"tls":{"root_ca_pem":123}}`, `{"tls":123}`, `{"tls":[]}`,
		`{"id":123}`, `{"request_key":"ok"} {}`, `{"request_key":"ok"} PRIVATE_VALUE`,
		`null`, `[]`, `"PRIVATE_VALUE"`, `123`, `true`, ``, `{`,
	} {
		t.Run(body, func(t *testing.T) {
			before := GRPCStopAction{RequestKey: "unchanged", ID: grpcStopCampaignID, TLS: model.GRPCReplayTLS{RootCAPEM: "old-root"}}
			got := before
			err := got.UnmarshalJSON([]byte(body))
			if err == nil || strings.Contains(err.Error(), "PRIVATE_") {
				t.Fatal("malformed stop accepted or private input exposed", err)
			}
			if !reflect.DeepEqual(got, before) {
				t.Fatal("failed decoding partially changed the input", got)
			}
		})
	}
}
