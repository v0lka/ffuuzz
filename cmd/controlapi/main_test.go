package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"ffuuzz/internal/config"
	"ffuuzz/internal/controlapi"
	"ffuuzz/internal/model"
	"ffuuzz/internal/operations"
	"ffuuzz/internal/settings"
)

func contractRoot() string {
	_, source, _, _ := runtime.Caller(0)
	return filepath.Dir(filepath.Dir(filepath.Dir(source)))
}

// A backend wire change must regenerate the document used by the frontend.
func TestGeneratedControlAPIContractIsCurrent(t *testing.T) {
	root := contractRoot()
	actual, err := generate(root)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := os.ReadFile(filepath.Join(root, "specs/contracts/control-api.openapi.json"))
	if err != nil || string(saved) != string(append(actual, '\n')) {
		t.Fatal("control API contract is stale; run go run ./cmd/controlapi", err)
	}
}

// Validate encoder output, rather than comparing another copy of the fields.
func TestControlAPIContractMatchesSerializedViews(t *testing.T) {
	raw, err := generate(contractRoot())
	if err != nil {
		t.Fatal(err)
	}
	var document any
	if err := json.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	compiler := jsonschema.NewCompiler()
	if err := compiler.AddResource("https://ffuuzz.invalid/control-api", document); err != nil {
		t.Fatal(err)
	}
	id := "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	campaign := &model.Campaign{ID: id, Status: model.CampaignRunning, Config: model.CampaignConfig{Target: model.TargetURL{BaseURL: "https://private.invalid"}}}
	finding := model.Finding{ID: id, CampaignID: id, Type: model.FindingTimeout, Status: model.FindingConfirmed, Severity: model.SeverityInfo, OWASPCategory: model.OWASPCatUncategorized}
	for _, tc := range []struct {
		name  string
		value any
	}{
		{"Campaign", controlapi.Campaign(campaign)},
		{"CaptureStatus", model.CaptureStatus{}},
		{"CampaignStats", model.CampaignStats{CampaignID: id, Status: model.CampaignRunning}},
		{"CampaignConfig", model.CampaignConfig{}},
		{"Finding", finding},
		{"ReproductionArtifact", model.ArtifactPayload{MutationSeed: 9223372036854775807, FailureCriterion: model.FailureCriterion{Type: model.FindingTimeout}}},
		{"RecordingSession", model.RecordingSession{ID: id}},
		{"ConfigResponse", settings.BuildView(nil)},
		{"ConfigUpdate", settings.Update{}},
		{"RuntimeSettings", settings.RuntimeView{Fields: map[string]settings.RuntimeField{"workers": {Source: config.SettingFlag, Effective: "8"}}, RestartRequired: true}},
		{"Operation", operations.Operation{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			compiled, err := compiler.Compile("https://ffuuzz.invalid/control-api#/components/schemas/" + tc.name)
			if err != nil {
				t.Fatal(err)
			}
			encoded, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatal(err)
			}
			var value any
			if err := json.Unmarshal(encoded, &value); err != nil {
				t.Fatal(err)
			}
			if err := compiled.Validate(value); err != nil {
				t.Fatal(err)
			}
			if tc.name == "Campaign" && (strings.Contains(string(encoded), "private.invalid") || strings.Contains(string(encoded), "tests_done")) {
				t.Fatal("private campaign fields escaped the view")
			}
			if tc.name == "ReproductionArtifact" {
				object := value.(map[string]any)
				object["mutation_seed"] = float64(9223372036854775807)
				if compiled.Validate(object) == nil {
					t.Fatal("numeric replay seed lost its string contract")
				}
			}
		})
	}
	// An unknown state must fail even if all the other fields are structurally valid.
	compiled, err := compiler.Compile("https://ffuuzz.invalid/control-api#/components/schemas/Campaign")
	if err != nil {
		t.Fatal(err)
	}
	campaign.Status = "UNKNOWN"
	campaign.CreatedAt = time.Now()
	encoded, _ := json.Marshal(controlapi.Campaign(campaign))
	var value any
	_ = json.Unmarshal(encoded, &value)
	if compiled.Validate(value) == nil {
		t.Fatal("unknown lifecycle state accepted")
	}
}
