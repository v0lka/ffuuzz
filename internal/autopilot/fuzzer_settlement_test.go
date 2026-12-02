package autopilot

import (
	"context"
	"testing"

	"github.com/google/uuid"
)

// Sharing settlement must preserve action scope, terminal mapping and receipts.
func TestFuzzerSettlementKeepsCreateAndStartLinksSeparate(t *testing.T) {
	for _, status := range []string{"COMPLETED", "FAILED", "INTERRUPTED"} {
		t.Run(status, func(t *testing.T) {
			f, binding, host, _ := fuzzerFixture(t, "run_terminal")
			actions, resources := map[string]string{}, map[string]string{}
			for _, kind := range []string{"campaign_create", "campaign_start"} {
				a, err := f.service.AcceptAction(context.Background(), AcceptActionRequest{Command: f.cmd(kind), StepID: binding.StepID, Kind: kind})
				if err != nil {
					t.Fatal(err)
				}
				r, err := f.service.AttachResource(context.Background(), AttachResourceRequest{Command: f.cmd(kind + "/resource"), ActionID: a.EntityID, Kind: "operation", ResourceID: uuid.NewString()})
				if err != nil {
					t.Fatal(err)
				}
				actions[kind], resources[kind] = a.EntityID, r.EntityID
			}
			if err := host.settleCreate(context.Background(), binding, FuzzerOperation{Status: "QUEUED"}); err != nil {
				t.Fatal(err)
			}
			before, _ := f.service.Get(context.Background(), f.id)
			if before.Document.Actions[actions["campaign_create"]].Status != "running" {
				t.Fatal("queued creation settled")
			}
			if err := host.settleCreate(context.Background(), binding, FuzzerOperation{Status: status}); err != nil {
				t.Fatal(err)
			}
			v, _ := f.service.Get(context.Background(), f.id)
			want := "completed"
			if status != "COMPLETED" {
				want = "failed"
			}
			if v.Document.Actions[actions["campaign_create"]].Status != want || v.Document.Resources[resources["campaign_create"]].Status != "terminal" {
				t.Fatal("creation mapping changed")
			}
			if v.Document.Actions[actions["campaign_start"]].Status != "running" || v.Document.Resources[resources["campaign_start"]].Status == "terminal" {
				t.Fatal("creation settled start links")
			}
			seq := v.Document.LastSeq
			if err := host.settleCreate(context.Background(), binding, FuzzerOperation{Status: status}); err != nil {
				t.Fatal(err)
			}
			v, _ = f.service.Get(context.Background(), f.id)
			if v.Document.LastSeq != seq {
				t.Fatal("repeated observation wrote new settlements")
			}
			if err := host.settleOperationLinks(context.Background(), binding, "campaign_start", status); err != nil {
				t.Fatal(err)
			}
			v, _ = f.service.Get(context.Background(), f.id)
			if v.Document.Actions[actions["campaign_start"]].Status != want || v.Document.Resources[resources["campaign_start"]].Status != "terminal" {
				t.Fatal("start mapping changed")
			}
		})
	}
}
