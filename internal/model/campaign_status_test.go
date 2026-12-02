package model

import "testing"

func TestCampaignLifecycleRules(t *testing.T) {
	states := []CampaignStatus{CampaignCreated, CampaignStarting, CampaignRunning, CampaignStopping, CampaignStopped, CampaignFinished, CampaignFailed, "", "UNKNOWN"}
	// Each row lists the permitted next states, including restart and recovery.
	next := map[CampaignStatus][]CampaignStatus{
		CampaignCreated:  {CampaignStarting},
		CampaignStarting: {CampaignRunning, CampaignStopping, CampaignStopped, CampaignFailed},
		CampaignRunning:  {CampaignStopping, CampaignStopped, CampaignFinished, CampaignFailed},
		CampaignStopping: {CampaignStopped, CampaignFinished, CampaignFailed},
		CampaignStopped:  {CampaignStarting},
		CampaignFinished: {CampaignStarting},
		CampaignFailed:   {CampaignStarting},
	}
	for _, from := range states {
		t.Run(string(from), func(t *testing.T) {
			for _, to := range states {
				want := false
				for _, allowed := range next[from] {
					want = want || allowed == to
				}
				if got := from.CanTransitionTo(to); got != want {
					t.Errorf("%s -> %s: got %v, want %v", from, to, got, want)
				}
			}
			if from.CanEdit() != (from == CampaignCreated || from == CampaignStopped || from == CampaignFinished || from == CampaignFailed) {
				t.Fatal("editability changed", from)
			}
			terminal := from == CampaignStopped || from == CampaignFinished || from == CampaignFailed
			active := from == CampaignStarting || from == CampaignRunning || from == CampaignStopping
			if from.Terminal() != terminal || from.Active() != active || from.Valid() != (terminal || active || from == CampaignCreated) {
				t.Fatal("status classification changed", from)
			}
		})
	}
}
