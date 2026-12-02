package roles

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	spark "github.com/v0lka/sp4rk/llm"
)

func TestNativeFinishGuardCorrectsOnlyUncommittedCandidate(t *testing.T) {
	for _, structured := range []bool{false, true} {
		t.Run(fmt.Sprint(structured), func(t *testing.T) {
			req, _ := runnerFixture(t, "recon")
			good := contractResult(t, "recon")
			bad := good
			const foreign = "bb1d8b41-15c9-47dd-aef5-a29eb3b7f7c6"
			bad.Data = encodeContract(t, ReconData{OperationRefs: []string{foreign}, ExchangeRefs: []string{}, SetupDependencies: []SetupDependency{}, Coverage: Coverage{UsableOperationRefs: []string{foreign}, MissingInputs: []string{}}})
			calls, checks := 0, 0
			fn := runnerCallerFunc(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
				calls++
				for _, message := range request.Messages {
					if strings.Contains(message.Content, "PRIVATE_HOST_FACT") {
						t.Error("host validation detail reached model history")
						return nil, contract.ErrInvalid
					}
				}
				if calls == 2 && !strings.Contains(request.Messages[len(request.Messages)-1].Content, "ROLE_RESULT_REJECTED") {
					t.Error("native SDK did not deliver bounded correction guidance")
					return nil, contract.ErrInvalid
				}
				candidate := good
				if calls == 1 {
					candidate = bad
				}
				if structured {
					return runnerResponse("finish", encodeContract(t, candidate)), nil
				}
				return runnerFinishResponse(t, string(encodeContract(t, candidate))), nil
			})
			req.Caller = fn
			if structured {
				req.Caller = &structuredFinishFactory{clone: fn}
			}
			req.Authorize = func(context.Context, string) error {
				t.Error("result correction dispatched a role tool")
				return contract.ErrPermission
			}
			req.ValidateCandidate = func(_ context.Context, result *contract.RoleResult) error {
				checks++
				if ValidateResult("recon", result) != nil {
					t.Error("preflight copy changed the complete role-result shape")
					return contract.ErrInvalid
				}
				data, err := DecodeData("recon", result.Data)
				if err != nil || data.(*ReconData).OperationRefs[0] != contractID {
					return fmt.Errorf("PRIVATE_HOST_FACT: %w", contract.ErrRoleResult)
				}
				result.Summary = "validator must not rewrite the candidate"
				return nil
			}
			result, err := Run(context.Background(), req)
			if err != nil || result == nil || result.Summary != good.Summary || calls != 2 || checks != 2 || string(result.Data) != string(good.Data) {
				t.Fatal("native correction lost the original valid candidate", err, calls, checks)
			}
		})
	}
}

func TestNativeFinishGuardBoundsRejectionAndDoesNotRetryAuthorityFailure(t *testing.T) {
	for _, failure := range []error{contract.ErrRoleResult, contract.ErrPermission, contract.ErrConflict, context.Canceled, errors.Join(contract.ErrRoleResult, contract.ErrPermission), errors.Join(contract.ErrRoleResult, context.Canceled)} {
		req, answer := runnerFixture(t, "recon")
		calls := 0
		req.Caller = runnerCallerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
			calls++
			return runnerFinishResponse(t, answer), nil
		})
		req.ValidateCandidate = func(context.Context, *contract.RoleResult) error { return failure }
		result, err := Run(context.Background(), req)
		want := 1
		if failure == contract.ErrRoleResult {
			want = 3
		}
		if result != nil || !errors.Is(err, failure) || calls != want {
			t.Fatal("candidate rejection escaped the original claim/budget fence", failure, err, calls, want)
		}
	}
}

func TestNativeCandidateValidatorPanicEndsInference(t *testing.T) {
	req, answer := runnerFixture(t, "recon")
	calls := 0
	req.Caller = runnerCallerFunc(func(context.Context, spark.ChatRequest) (*spark.ChatResponse, error) {
		calls++
		return runnerFinishResponse(t, answer), nil
	})
	req.ValidateCandidate = func(context.Context, *contract.RoleResult) error { panic("PRIVATE_VALIDATOR_PANIC") }
	result, err := Run(context.Background(), req)
	if result != nil || !errors.Is(err, contract.ErrInvalid) || calls != 1 || strings.Contains(err.Error(), "PRIVATE") {
		t.Fatal("validator panic escaped the native boundary", err, calls)
	}
}
