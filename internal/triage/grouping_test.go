package triage

import (
	"encoding/json"
	"strings"
	"testing"

	"ffuuzz/internal/model"
)

func TestDiagnosticGroupingCorrelatesLocationsWithoutConflatingGenericErrors(t *testing.T) {
	body := []byte("java.lang.NullPointerException: failed 123\n at com.example.UserStore.load(UserStore.java:123)\n")
	first := DiagnosticGrouping(body)
	second := DiagnosticGrouping([]byte("java.lang.NullPointerException: failed 456\n at com.example.UserStore.load(UserStore.java:456)\n"))
	if first == nil || second == nil || first.Fingerprint != second.Fingerprint {
		t.Fatal("same stack with changing line numbers did not correlate")
	}
	a := model.Finding{CampaignID: "campaign", Method: "POST", Endpoint: "/users", Type: model.FindingServerError, Details: model.FindingDetails{Grouping: first}}
	b := a
	b.Method, b.Endpoint, b.MutationType = "GET", "/admin/account", "xml:xxe"
	if FindingGroupID(a) != FindingGroupID(b) {
		t.Fatal("concrete shared diagnostic must correlate across endpoints")
	}
	b.CampaignID = "other"
	if FindingGroupID(a) == FindingGroupID(b) {
		t.Fatal("group escaped campaign boundary")
	}
	for _, text := range []string{"500 internal error", "ValueError: invalid user", "SQLSTATE[23000]", strings.Repeat("x", 65537)} {
		if DiagnosticGrouping([]byte(text)) != nil {
			t.Fatal("generic or oversized text established a shared cause")
		}
	}
	other := DiagnosticGrouping([]byte("java.lang.NullPointerException: failed 123\n at com.example.InvoiceStore.load(InvoiceStore.java:123)\n"))
	if other == nil || other.Fingerprint == first.Fingerprint {
		t.Fatal("different call sites merged")
	}
	encoded, _ := json.Marshal(first)
	if strings.Contains(string(encoded), "UserStore") {
		t.Fatal("group metadata disclosed stack source")
	}
}

func TestGroupingFallbackUsesWholeEndpointAndRule(t *testing.T) {
	a := model.Finding{CampaignID: "c", Method: "GET", Endpoint: "/users/1/profile", Type: model.FindingServerError}
	b := a
	b.Endpoint = "/users/2/profile"
	if FindingGroupID(a) != FindingGroupID(b) {
		t.Fatal("equivalent normalized endpoint did not correlate")
	}
	b.Endpoint = "/users/search"
	if FindingGroupID(a) == FindingGroupID(b) {
		t.Fatal("shared first path segment merged unrelated findings")
	}
	b = a
	b.Details.RuleID = "different-rule"
	if FindingGroupID(a) == FindingGroupID(b) {
		t.Fatal("different formal criteria merged")
	}
}
