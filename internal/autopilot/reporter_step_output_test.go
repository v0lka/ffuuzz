package autopilot

import (
	"bytes"
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
)

func TestReporterStepResultPreservesNormalWireAndBoundsNearLimitResult(t *testing.T) {
	for _, oversized := range []bool{false, true} {
		name := "normal_wire_unchanged"
		if oversized {
			name = "valid_near_32KiB_role_result"
		}
		t.Run(name, func(t *testing.T) {
			result := &contract.RoleResult{SchemaVersion: 1, Outcome: "partial", Summary: "Saved analysis is incomplete", Data: factoryJSON(t, roles.ReconData{OperationRefs: []string{}, ExchangeRefs: []string{}, SetupDependencies: []roles.SetupDependency{}, Coverage: roles.Coverage{UsableOperationRefs: []string{}, MissingInputs: []string{}}}), Limitations: []string{"Saved coverage is incomplete"}, Questions: []string{}}
			if oversized {
				result.Limitations = []string{}
				for range 15 {
					result.Limitations = append(result.Limitations, strings.Repeat("L", 2048))
				}
				raw := factoryJSON(t, result)
				remaining := (32 << 10) - 50 - len(raw) - 3
				if remaining < 1 || remaining > 2048 {
					t.Fatal("fixture cannot reach the valid role-result boundary", remaining)
				}
				result.Limitations = append(result.Limitations, strings.Repeat("L", remaining))
			}
			if err := roles.ValidateResult("recon", result); err != nil {
				t.Fatal("the retained near-limit role result must be valid", err)
			}
			step := contract.ReportStep{Ref: uuid.NewString(), Role: "recon", Status: "partial", Required: true, Superseded: false, Result: result}
			full := factoryJSON(t, step)
			if (len(full) > 32<<10) != oversized {
				t.Fatal("fixture did not isolate envelope overhead from valid role-result size", len(full), len(factoryJSON(t, result)))
			}
			f, binding, host, source := reporterFixture(t, 0, func(source *contract.ReportSource) {
				source.Steps = append(source.Steps, step)
			})
			before, err := f.service.GetSnapshot(context.Background(), f.id, source.SourceRef)
			if err != nil {
				t.Fatal(err)
			}
			tool := reporterTools(t, host, binding)["get_step_result"]
			if !strings.Contains(tool.Description(), "data_omitted") {
				t.Fatal("the reader did not explain incomplete projections")
			}
			output, err := tool.Execute(context.Background(), factoryJSON(t, map[string]string{"step_id": step.Ref}))
			if err != nil || output.IsError || len(output.Content) > 32<<10 {
				t.Fatal("a valid retained step became unreadable through its bounded tool", err, len(output.Content))
			}
			if !oversized {
				if !bytes.Equal([]byte(output.Content), full) || strings.Contains(output.Content, "data_omitted") {
					t.Fatal("a normal step result changed its established wire shape")
				}
			} else {
				var fields map[string]json.RawMessage
				if json.Unmarshal([]byte(output.Content), &fields) != nil || string(fields["result"]) != "null" {
					t.Fatal("omission must explicitly return result:null")
				}
				var projection struct {
					contract.ReportStep
					Summary     string `json:"summary"`
					DataOmitted bool   `json:"data_omitted"`
				}
				if json.Unmarshal([]byte(output.Content), &projection) != nil || !projection.DataOmitted || projection.Result != nil || projection.Summary != result.Summary || projection.Ref != step.Ref || projection.Role != step.Role || projection.Status != step.Status || projection.Required != step.Required || projection.Superseded != step.Superseded {
					t.Fatal("oversized result omitted factual metadata or concealed incomplete data", output.Content)
				}
				if strings.Contains(output.Content, `"limitations"`) || strings.Contains(output.Content, `"outcome":"ready"`) {
					t.Fatal("omitted result was presented as a complete validated role result")
				}
			}
			after, err := f.service.GetSnapshot(context.Background(), f.id, source.SourceRef)
			frozen, _, readErr := f.service.GetReportSource(context.Background(), f.id, source.SourceRef)
			if err != nil || readErr != nil || !bytes.Equal(before.Content, after.Content) || before.SHA256 != after.SHA256 || !reflect.DeepEqual(frozen.Steps[len(frozen.Steps)-1], step) {
				t.Fatal("bounded projection modified the immutable retained report result", err, readErr)
			}
		})
	}
}
