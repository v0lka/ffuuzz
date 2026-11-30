package cli

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/roles"
	"github.com/google/uuid"
)

func credentialPolicySnapshot(t *testing.T, store *executionImportStore, task, id string, refs []string) {
	t.Helper()
	grants := []map[string]any{}
	for _, ref := range refs {
		grants = append(grants, map[string]any{"ref": ref, "destinations": []string{"http://fixture.test"}, "headers": []string{"authorization", "cookie"}})
	}
	raw := rolePipelineJSON(t, map[string]any{"schema_version": 1, "targets": []any{map[string]any{"origin": "http://fixture.test", "allow_paths": []string{"/"}, "exclude_paths": []string{}, "methods": []string{"GET"}}}, "credentials": grants, "tools": map[string][]string{"triage": {"reproduce_finding"}}, "redirects": "none"})
	parsed, err := policy.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	content := parsed.CanonicalJSON()
	store.snapshots[id] = contract.Snapshot{ID: id, TaskID: task, Kind: "constraints", Content: content, SHA256: fuzzerSHA(content), Available: true, ExpiresAt: time.Now().Add(time.Hour)}
}

func attemptCredentialFixture(t *testing.T) (*autopilot.TaskService, *executionImportStore, contract.ReproductionAttempt) {
	t.Helper()
	service, store, binding, _, _, finding := triageProjectionFixture(t)
	doc := &store.view.Document
	epoch := uuid.NewString()
	doc.Task.Epoch, doc.Task.PlanVersion = epoch, binding.PlanVersion
	doc.Task.ApprovedConstraintsRef = uuid.NewString()
	credentialPolicySnapshot(t, store, binding.TaskID, binding.Input.ConstraintsRef, []string{"session", "frozen-only", "not-from-source"})
	credentialPolicySnapshot(t, store, binding.TaskID, doc.Task.ApprovedConstraintsRef, []string{"session", "current-only", "not-from-source"})
	source := doc.Delegations[binding.Input.Input.Sources[0].ID]
	state := doc.FuzzerSteps[source.StepID]
	state.CredentialRefs = []string{"source-only", "current-only", "session", "frozen-only"}
	doc.FuzzerSteps[source.StepID] = state
	step := doc.Steps[binding.StepID]
	step.Status = "running"
	doc.Steps[step.ID] = step
	binding.DelegationID = uuid.NewString()
	raw := rolePipelineJSON(t, binding.Input)
	doc.Delegations[binding.DelegationID] = contract.Delegation{ID: binding.DelegationID, StepID: binding.StepID, PlanVersion: binding.PlanVersion, Epoch: epoch, Status: "running", Execution: &contract.DelegationExecution{RoleID: "triage", Input: raw, InputSHA256: fuzzerSHA(raw)}}
	record := contract.ReproductionAttempt{ID: uuid.NewString(), Epoch: epoch, ClaimID: uuid.NewString(), State: contract.AttemptRunning, Owner: contract.AttemptOwner{TaskID: binding.TaskID, StepID: binding.StepID, DelegationID: binding.DelegationID, PlanVersion: binding.PlanVersion}, Source: contract.AttemptSource{CampaignID: state.CampaignID, OccurrenceRunID: state.RunID, ArtifactRunID: uuid.NewString(), FindingID: finding}}
	return service, store, record
}

func TestAttemptCredentialsUseOnlyOwnedOccurrenceFrozenAndCurrentIntersection(t *testing.T) {
	service, store, record := attemptCredentialFixture(t)
	refs, err := attemptCredentialRefs(context.Background(), service, record)
	if err != nil || !reflect.DeepEqual(refs, []string{"session"}) {
		t.Fatal("credential authority was lost or expanded beyond its three ceilings", refs, err)
	}
	// Historical artifact provenance cannot select a different run's authority.
	record.Source.ArtifactRunID = uuid.NewString()
	refs, err = attemptCredentialRefs(context.Background(), service, record)
	if err != nil || !reflect.DeepEqual(refs, []string{"session"}) {
		t.Fatal("historical artifact run replaced the selected occurrence authority", refs, err)
	}
	refs[0] = "caller-change"
	again, err := attemptCredentialRefs(context.Background(), service, record)
	if err != nil || !reflect.DeepEqual(again, []string{"session"}) {
		t.Fatal("returned references aliased accepted task metadata", again, err)
	}
	// Revocation leaves no credential selected; the unchanged per-send policy
	// rejects any sensitive header instead of promoting a different grant.
	current := uuid.NewString()
	credentialPolicySnapshot(t, store, record.Owner.TaskID, current, []string{"not-from-source"})
	store.view.Document.Task.ApprovedConstraintsRef = current
	refs, err = attemptCredentialRefs(context.Background(), service, record)
	if err != nil || refs == nil || len(refs) != 0 {
		t.Fatal("revoked source grant was silently replaced", refs, err)
	}
}

func TestAttemptCredentialsSelectExactOccurrenceAmongDependencies(t *testing.T) {
	service, store, record := attemptCredentialFixture(t)
	doc := &store.view.Document
	triage := doc.Delegations[record.Owner.DelegationID]
	triageInput, err := roles.ParseInput("triage", triage.Execution.Input)
	if err != nil {
		t.Fatal(err)
	}
	first := doc.Delegations[triageInput.Input.Sources[0].ID]
	secondInput, err := roles.ParseInput("fuzzer", first.Execution.Input)
	if err != nil {
		t.Fatal(err)
	}
	secondInput.StepID = uuid.NewString()
	secondID, campaign, run, operation, action := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	raw := rolePipelineJSON(t, secondInput)
	doc.Steps[secondInput.StepID] = contract.Step{ID: secondInput.StepID, Role: "fuzzer", Status: "completed"}
	doc.Delegations[secondID] = contract.Delegation{ID: secondID, StepID: secondInput.StepID, PlanVersion: first.PlanVersion, Status: "completed", Execution: &contract.DelegationExecution{RoleID: "fuzzer", Input: raw, InputSHA256: fuzzerSHA(raw)}, Result: &contract.RoleResult{SchemaVersion: 1, Outcome: "ready", Summary: "Another owned source", Limitations: []string{}, Questions: []string{}, Data: rolePipelineJSON(t, roles.FuzzerData{OperationRefs: []string{operation}, CampaignRefs: []string{campaign}, RunRefs: []string{run}, StatisticsRefs: []string{run}, FindingRefs: []string{}, CompletionCondition: "run_terminal"})}}
	doc.FuzzerSteps[secondInput.StepID] = contract.FuzzerStep{StepID: secondInput.StepID, CampaignID: campaign, RunID: run, StartOperationID: operation, CredentialRefs: []string{"not-from-source"}}
	doc.Actions[action] = contract.Action{ID: action, StepID: secondInput.StepID, Kind: "campaign_start", Status: "completed"}
	for _, resource := range []contract.Resource{{ID: uuid.NewString(), ActionID: action, Kind: "run", ResourceID: campaign, RunID: run, Status: "terminal"}, {ID: uuid.NewString(), ActionID: action, Kind: "operation", ResourceID: operation, Status: "terminal"}} {
		doc.Resources[resource.ID] = resource
	}
	triageInput.Input.Sources = append(triageInput.Input.Sources, roles.Source{Kind: "step_result", ID: secondID})
	triage.Execution.Input = rolePipelineJSON(t, triageInput)
	triage.Execution.InputSHA256 = fuzzerSHA(triage.Execution.Input)
	refs, err := attemptCredentialRefs(context.Background(), service, record)
	if err != nil || !reflect.DeepEqual(refs, []string{"session"}) {
		t.Fatal("another selected source widened this occurrence's authority", refs, err)
	}
	record.Source.CampaignID, record.Source.OccurrenceRunID = campaign, run
	refs, err = attemptCredentialRefs(context.Background(), service, record)
	if err != nil || !reflect.DeepEqual(refs, []string{"not-from-source"}) {
		t.Fatal("resolver did not select the second exact source", refs, err)
	}
}

func TestAttemptCredentialsRejectMismatchedOrUnavailableAuthority(t *testing.T) {
	for _, fault := range []string{"foreign_occurrence", "foreign_campaign", "foreign_owner", "wrong_claim_state", "cancelled", "old_epoch", "input_digest", "wrong_role", "missing_policy", "expired_policy", "policy_unavailable", "policy_kind", "tool_revoked", "source_digest", "source_links", "duplicate_source_refs", "stop"} {
		t.Run(fault, func(t *testing.T) {
			service, store, record := attemptCredentialFixture(t)
			doc := &store.view.Document
			delegation := doc.Delegations[record.Owner.DelegationID]
			var input struct {
				Input struct {
					Sources []struct{ ID string }
				}
			}
			if json.Unmarshal(delegation.Execution.Input, &input) != nil || len(input.Input.Sources) != 1 {
				t.Fatal("invalid source fixture")
			}
			source := doc.Delegations[input.Input.Sources[0].ID]
			switch fault {
			case "foreign_occurrence":
				record.Source.OccurrenceRunID = uuid.NewString()
			case "foreign_campaign":
				record.Source.CampaignID = uuid.NewString()
			case "foreign_owner":
				record.Owner.DelegationID = uuid.NewString()
			case "wrong_claim_state":
				record.State = contract.AttemptReserved
			case "cancelled":
				record.CancelRequested = true
			case "old_epoch":
				record.Epoch = uuid.NewString()
			case "input_digest":
				delegation.Execution.InputSHA256 = strings.Repeat("f", 64)
			case "wrong_role":
				delegation.Execution.RoleID = "recon"
			case "missing_policy":
				delete(store.snapshots, doc.Task.ApprovedConstraintsRef)
			case "expired_policy", "policy_unavailable", "policy_kind":
				snapshot := store.snapshots[doc.Task.ApprovedConstraintsRef]
				switch fault {
				case "expired_policy":
					snapshot.ExpiresAt = time.Now().Add(-time.Minute)
				case "policy_unavailable":
					snapshot.Available = false
				default:
					snapshot.Kind = "input"
				}
				store.snapshots[snapshot.ID] = snapshot
			case "tool_revoked":
				snapshot := store.snapshots[doc.Task.ApprovedConstraintsRef]
				snapshot.Content = []byte(strings.Replace(string(snapshot.Content), `"reproduce_finding"`, `"list_findings"`, 1))
				snapshot.SHA256 = fuzzerSHA(snapshot.Content)
				store.snapshots[snapshot.ID] = snapshot
			case "source_digest":
				source.Execution.InputSHA256 = strings.Repeat("f", 64)
				doc.Delegations[source.ID] = source
			case "source_links":
				for id, resource := range doc.Resources {
					if resource.Kind == "operation" {
						delete(doc.Resources, id)
					}
				}
			case "duplicate_source_refs":
				state := doc.FuzzerSteps[source.StepID]
				state.CredentialRefs = []string{"session", "session"}
				doc.FuzzerSteps[source.StepID] = state
			case "stop":
				store.view.StopRequested = true
			}
			refs, err := attemptCredentialRefs(context.Background(), service, record)
			if err == nil || len(refs) != 0 {
				t.Fatal("unverified credential authority was used", refs, err)
			}
		})
	}
}

func TestAttemptCredentialsEmptySourceDoesNotImportNewApproval(t *testing.T) {
	service, store, record := attemptCredentialFixture(t)
	doc := &store.view.Document
	for step, state := range doc.FuzzerSteps {
		state.CredentialRefs = nil // legacy/no-credential source remains unprivileged
		doc.FuzzerSteps[step] = state
	}
	refs, err := attemptCredentialRefs(context.Background(), service, record)
	if err != nil || refs == nil || len(refs) != 0 {
		t.Fatal("new policy grants supplied authority absent from the source", refs, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := attemptCredentialRefs(ctx, service, record); !errors.Is(err, context.Canceled) {
		t.Fatal("cancelled resolver continued reading authority", err)
	}
}
