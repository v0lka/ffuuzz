package engine

import (
	"context"
	"errors"
	"testing"

	"ffuuzz/internal/model"
)

func TestCampaignTransitionsRetainCASAndStorageErrors(t *testing.T) {
	storageErr := errors.New("storage unavailable")
	for _, tc := range []struct {
		name    string
		target  model.CampaignStatus
		from    []model.CampaignStatus
		results []bool
		errs    []error
		ok      bool
		wantErr error
		calls   int
	}{
		{"first_match", model.CampaignStopping, []model.CampaignStatus{model.CampaignRunning, model.CampaignStarting}, []bool{true}, nil, true, nil, 1},
		{"fallback_after_conflict", model.CampaignStopping, []model.CampaignStatus{model.CampaignRunning, model.CampaignStarting}, []bool{false, true}, nil, true, nil, 2},
		{"no_matching_state", model.CampaignStopped, []model.CampaignStatus{model.CampaignRunning, model.CampaignStopping}, []bool{false, false}, nil, false, nil, 2},
		{"command_storage_failure", model.CampaignStopping, []model.CampaignStatus{model.CampaignRunning, model.CampaignStarting}, []bool{false}, []error{storageErr}, false, storageErr, 1},
		{"final_second_failure", model.CampaignFinished, []model.CampaignStatus{model.CampaignRunning, model.CampaignStopping}, []bool{false, false}, []error{nil, storageErr}, false, storageErr, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			e := &Engine{campaigns: &mockCampaignStore{updateStatusFn: func(_ context.Context, id string, old, next model.CampaignStatus) (bool, error) {
				if id != "campaign" || old != tc.from[calls] || next != tc.target {
					t.Fatal("unexpected optimistic transition", id, old, next)
				}
				i := calls
				calls++
				var err error
				if i < len(tc.errs) {
					err = tc.errs[i]
				}
				return tc.results[i], err
			}}}
			ok, err := e.transitionCampaign(context.Background(), "campaign", tc.target, tc.from...)
			if ok != tc.ok || !errors.Is(err, tc.wantErr) || calls != tc.calls {
				t.Fatal(ok, err, calls)
			}
		})
	}
	t.Run("terminal_cannot_be_rewritten", func(t *testing.T) {
		e := &Engine{campaigns: &mockCampaignStore{updateStatusFn: func(context.Context, string, model.CampaignStatus, model.CampaignStatus) (bool, error) {
			t.Fatal("terminal status reached storage")
			return true, nil
		}}}
		if ok, err := e.transitionCampaign(context.Background(), "campaign", model.CampaignFailed, model.CampaignFinished); ok || err == nil {
			t.Fatal(ok, err)
		}
	})
}
