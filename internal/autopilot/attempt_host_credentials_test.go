package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/traffic"
)

func attemptCredentialPolicy(origin string) string {
	grant := `"credentials":[{"ref":"session","destinations":["` + origin + `"],"headers":["authorization","cookie"]}]`
	return strings.Replace(attemptTrafficPolicy, `"credentials":[]`, grant, 1)
}

func reservedCredentialAttempt(t *testing.T) (fixture, *attemptMemoryStore, *admissionStore, *contract.ReproductionAttempt) {
	t.Helper()
	f, ledger, budget, req := attemptTrafficFoundationPolicy(t, attemptCredentialPolicy("http://fixture.test"))
	req.Runs = 3
	record, err := f.service.ReserveReproductionAttempt(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	return f, ledger, budget, record
}

func credentialAttemptRequest(t *testing.T, ctx context.Context) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://fixture.test/api/status", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "fixture-authorization")
	req.Header.Set("Cookie", "fixture-cookie")
	return req
}

func TestAttemptHostResolvesCredentialsOnceAndPreservesRetryIdentity(t *testing.T) {
	f, ledger, budget, record := reservedCredentialAttempt(t)
	prepared, allow := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(allow) })
	defer release()
	refs := []string{"session"}
	var resolutions, preparations, consumers atomic.Int64
	host, err := NewAttemptHost(f.service, AttemptPorts{
		CredentialRefs: func(_ context.Context, claimed contract.ReproductionAttempt) ([]string, error) {
			resolutions.Add(1)
			if claimed.ID != record.ID || claimed.State != contract.AttemptRunning || !validID(claimed.ClaimID) {
				return nil, contract.ErrPermission
			}
			return refs, nil
		},
		Prepare: func(context.Context, contract.ReproductionAttempt) (AttemptRunner, error) {
			preparations.Add(1)
			close(prepared)
			<-allow
			return func(ctx context.Context, runs int) (contract.AttemptResult, error) {
				consumers.Add(1)
				if err := traffic.HTTPGuardFromContext(ctx).Check(ctx, credentialAttemptRequest(t, ctx)); err != nil {
					return contract.AttemptResult{}, err
				}
				return attemptHostNegativeResult(runs), nil
			}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := StartAttemptRequest{TaskID: f.id, AttemptID: record.ID}
	if _, err := host.Start(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	attemptHostAwait(t, prepared, "claimed attempt did not resolve credentials and prepare")
	run := attemptHostRun(t, f.service, f.id, record.ID)
	// Preparation proves that the resolver result was already copied. A caller
	// retaining its slice cannot replace authority while preparation is pending.
	refs[0] = "changed-after-resolution"
	for range 8 {
		again, err := host.Start(context.Background(), req)
		if err != nil || again.ID != record.ID {
			t.Fatal("identical retry recomputed credential authority", again, err)
		}
	}
	if run.credentialRefs != nil {
		t.Fatal("resolved credentials replaced the accepted Start request identity")
	}
	release()
	attemptHostAwait(t, run.done, "credential attempt did not settle and drain")
	saved, err := ledger.GetAttempt(context.Background(), f.id, record.ID)
	if err != nil || saved.State != contract.AttemptCompleted || resolutions.Load() != 1 || preparations.Load() != 1 || consumers.Load() != 1 || len(budget.requests) != 0 {
		t.Fatal("authorized reproduction or once-only lifecycle failed", saved, err, resolutions.Load(), preparations.Load(), consumers.Load())
	}
	terminal, err := host.Start(context.Background(), req)
	if err != nil || !reflect.DeepEqual(saved, terminal) || resolutions.Load() != 1 {
		t.Fatal("terminal retry resolved or executed authority again", terminal, err)
	}
}

func TestAttemptHostCredentialResolverRejectsExplicitOverrideBeforeRegistration(t *testing.T) {
	f, ledger, _, record := reservedCredentialAttempt(t)
	var resolutions, preparations atomic.Int64
	host, err := NewAttemptHost(f.service, AttemptPorts{
		CredentialRefs: func(context.Context, contract.ReproductionAttempt) ([]string, error) {
			resolutions.Add(1)
			return []string{"session"}, nil
		},
		Prepare: func(context.Context, contract.ReproductionAttempt) (AttemptRunner, error) {
			preparations.Add(1)
			return nil, contract.ErrPermission
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = host.Start(context.Background(), StartAttemptRequest{TaskID: f.id, AttemptID: record.ID, CredentialRefs: []string{"session"}})
	saved, readErr := ledger.GetAttempt(context.Background(), f.id, record.ID)
	f.service.mu.Lock()
	registered := len(f.service.attemptRuns)
	f.service.mu.Unlock()
	if !errors.Is(err, contract.ErrConflict) || readErr != nil || saved.State != contract.AttemptReserved || saved.ClaimID != "" || registered != 0 || resolutions.Load() != 0 || preparations.Load() != 0 {
		t.Fatal("explicit refs overrode the resolver or consumed a lifecycle slot", saved, err, readErr, registered)
	}
}

func TestAttemptHostCredentialResolutionFailureSettlesWithoutPreparation(t *testing.T) {
	for _, fault := range []string{"denied", "invalid_refs", "panic"} {
		t.Run(fault, func(t *testing.T) {
			f, _, budget, record := reservedCredentialAttempt(t)
			entered, allow := make(chan struct{}), make(chan struct{})
			release := sync.OnceFunc(func() { close(allow) })
			defer release()
			var preparations atomic.Int64
			host, err := NewAttemptHost(f.service, AttemptPorts{
				CredentialRefs: func(context.Context, contract.ReproductionAttempt) ([]string, error) {
					close(entered)
					<-allow
					switch fault {
					case "denied":
						return nil, contract.ErrPermission
					case "invalid_refs":
						return []string{"session", "session"}, nil
					default:
						panic("private resolver failure")
					}
				},
				Prepare: func(context.Context, contract.ReproductionAttempt) (AttemptRunner, error) {
					preparations.Add(1)
					return nil, contract.ErrPermission
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := host.Start(context.Background(), StartAttemptRequest{TaskID: f.id, AttemptID: record.ID}); err != nil {
				t.Fatal(err)
			}
			attemptHostAwait(t, entered, "resolver was not reached after claim")
			run := attemptHostRun(t, f.service, f.id, record.ID)
			release()
			attemptHostAwait(t, run.done, "failed resolver did not release its lifecycle slot")
			saved, err := f.service.GetReproductionAttempt(context.Background(), f.id, record.ID)
			f.service.mu.Lock()
			remaining := len(f.service.attemptRuns)
			f.service.mu.Unlock()
			want := map[string]string{"denied": "PERMISSION_DENIED", "invalid_refs": "INVALID_EXECUTION_RESULT", "panic": "EXECUTION_FAILED"}[fault]
			if err != nil || saved.State != contract.AttemptFailed || saved.Result.ErrorCode != want || saved.Result.Verdict != "unknown" || preparations.Load() != 0 || len(budget.requests) != 0 || remaining != 0 || f.service.attemptTrafficActive(f.id) {
				t.Fatal("resolver failure opened inputs/effects or leaked ownership", saved, err, preparations.Load())
			}
		})
	}
}

func TestAttemptHostResolvedCredentialsStillCheckCurrentApproval(t *testing.T) {
	f, _, budget, record := reservedCredentialAttempt(t)
	prepared, allow := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(allow) })
	defer release()
	host, err := NewAttemptHost(f.service, AttemptPorts{
		CredentialRefs: func(context.Context, contract.ReproductionAttempt) ([]string, error) { return []string{"session"}, nil },
		Prepare: func(context.Context, contract.ReproductionAttempt) (AttemptRunner, error) {
			close(prepared)
			<-allow
			return func(ctx context.Context, runs int) (contract.AttemptResult, error) {
				if err := traffic.HTTPGuardFromContext(ctx).Check(ctx, credentialAttemptRequest(t, ctx)); err != nil {
					return contract.AttemptResult{}, err
				}
				return attemptHostNegativeResult(runs), nil
			}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := StartAttemptRequest{TaskID: f.id, AttemptID: record.ID}
	if _, err := host.Start(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	attemptHostAwait(t, prepared, "credential attempt did not prepare")
	run := attemptHostRun(t, f.service, f.id, record.ID)
	ref := addPolicy(t, f, attemptTrafficPolicy)
	if _, err := f.service.ApproveConstraints(context.Background(), ApproveConstraintsRequest{Command: f.cmd("revoke-credential-after-resolution"), ConstraintsRef: ref, Limits: contract.DefaultLimits()}); err != nil {
		t.Fatal(err)
	}
	if again, err := host.Start(context.Background(), req); err != nil || again.ID != record.ID {
		t.Fatal("policy revocation changed the accepted retry identity", again, err)
	}
	release()
	attemptHostAwait(t, run.done, "revoked attempt did not settle")
	saved, err := f.service.GetReproductionAttempt(context.Background(), f.id, record.ID)
	if err != nil || saved.State != contract.AttemptFailed || saved.Result.ErrorCode != "PERMISSION_DENIED" || len(budget.requests) != 0 {
		t.Fatal("resolved credentials bypassed current user approval", saved, err)
	}
}

func TestTriageAttemptCarriesTrustedCredentialSelectionToGuard(t *testing.T) {
	for _, scenario := range []string{"approved", "unapproved", "wrong_destination"} {
		t.Run(scenario, func(t *testing.T) {
			rawPolicy := attemptCredentialPolicy("http://fixture.test")
			switch scenario {
			case "unapproved":
				rawPolicy = attemptTrafficPolicy
			case "wrong_destination":
				rawPolicy = strings.Replace(attemptCredentialPolicy("http://other.test"), `"targets":[`, `"targets":[{"origin":"http://other.test","allow_paths":["/api"],"exclude_paths":[],"methods":["GET"]},`, 1)
			}
			f, _, budget, req := attemptTrafficFoundationPolicy(t, rawPolicy)
			view, err := f.service.Get(context.Background(), f.id)
			if err != nil {
				t.Fatal(err)
			}
			d := view.Document.Delegations[req.DelegationID]
			input, err := roles.ParseInput("triage", d.Execution.Input)
			if err != nil {
				t.Fatal(err)
			}
			binding := RoleBinding{TaskID: f.id, DelegationID: d.ID, StepID: d.StepID, RoleID: "triage", PlanVersion: d.PlanVersion, Input: *input}
			var resolutions, consumers atomic.Int64
			attempts, err := NewAttemptHost(f.service, AttemptPorts{
				CredentialRefs: func(context.Context, contract.ReproductionAttempt) ([]string, error) {
					resolutions.Add(1)
					return []string{"session"}, nil
				},
				Prepare: func(context.Context, contract.ReproductionAttempt) (AttemptRunner, error) {
					return func(ctx context.Context, runs int) (contract.AttemptResult, error) {
						consumers.Add(1)
						if err := traffic.HTTPGuardFromContext(ctx).Check(ctx, credentialAttemptRequest(t, ctx)); err != nil {
							return contract.AttemptResult{}, err
						}
						return attemptHostNegativeResult(runs), nil
					}, nil
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			host, err := NewActiveTriageHost(f.service, TriagePorts{
				Input: func(context.Context, RoleBinding) (TriageInputInfo, error) {
					return TriageInputInfo{FindingRefs: []string{req.Source.FindingID}, RunRefs: []string{req.Source.OccurrenceRunID}}, nil
				},
				Detail: func(context.Context, RoleBinding, string) (TriageFindingDetail, error) {
					return TriageFindingDetail{}, nil
				},
				Evidence: func(context.Context, RoleBinding, string) (TriageFindingEvidence, error) {
					return TriageFindingEvidence{}, nil
				},
				Source: func(context.Context, RoleBinding, string, string) (contract.AttemptSource, error) {
					return req.Source, nil
				},
			}, attempts)
			if err != nil {
				t.Fatal(err)
			}
			tool := triageToolByName(t, host, binding, "reproduce_finding")
			args := factoryJSON(t, map[string]any{"finding_ref": req.Source.FindingID, "run_ref": req.Source.OccurrenceRunID, "runs": 3})
			result, err := tool.Execute(context.Background(), args)
			var accepted triageAttemptObservation
			if err != nil || json.Unmarshal([]byte(result.Content), &accepted) != nil || !validID(accepted.AttemptRef) {
				t.Fatal("Triage did not accept a scoped attempt", result, err)
			}
			record, err := f.service.WaitReproductionAttempt(context.Background(), WaitAttemptRequest{TaskID: f.id, AttemptID: accepted.AttemptRef, Wait: 5 * time.Second})
			if err != nil || resolutions.Load() != 1 || consumers.Load() != 1 || len(budget.requests) != 0 {
				t.Fatal("Triage lost its one-time credential binding", record, err)
			}
			if scenario == "approved" {
				if record.State != contract.AttemptCompleted {
					t.Fatal("approved authentication was not passed to the guard", record)
				}
			} else if record.State != contract.AttemptFailed || record.Result.ErrorCode != "PERMISSION_DENIED" || record.Result.Verdict != "unknown" {
				t.Fatal("credential selection widened user permission", record)
			}
			if again, err := tool.Execute(context.Background(), args); err != nil || !strings.Contains(again.Content, record.ID) || resolutions.Load() != 1 || consumers.Load() != 1 {
				t.Fatal("Triage retry changed or repeated credential-bound work", again, err)
			}
		})
	}
}
