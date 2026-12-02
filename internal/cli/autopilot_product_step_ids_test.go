package cli

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/google/uuid"
)

// Controlled product models copy actual host context. They neither derive the
// host's UUID algorithm nor substitute invented IDs when the packet is absent.
func autopilotProductNewStepIDs(raw json.RawMessage, count int) ([]string, error) {
	var context struct {
		NewStepIDs []string `json:"new_step_ids"`
	}
	if json.Unmarshal(raw, &context) != nil || count < 1 || count > 32 || len(context.NewStepIDs) < count || len(context.NewStepIDs) > 32 {
		return nil, errors.New("Planner did not receive enough host-issued step IDs")
	}
	seen := map[string]bool{}
	for _, issued := range context.NewStepIDs {
		id, err := uuid.Parse(issued)
		if err != nil || id.String() != issued || seen[issued] {
			return nil, errors.New("Planner received invalid host-issued step IDs")
		}
		seen[issued] = true
	}
	return append([]string(nil), context.NewStepIDs[:count]...), nil
}

func TestAutopilotProductStepIDsRequireActualHostPacket(t *testing.T) {
	const first = "44444444-4444-5444-8444-444444444444"
	const second = "55555555-5555-5555-8555-555555555555"
	for _, raw := range []string{`{}`, `{"new_step_ids":null}`, `{"new_step_ids":[]}`, `{"new_step_ids":["recon-1"]}`, `{"new_step_ids":["` + first + `","` + first + `"]}`} {
		if _, err := autopilotProductNewStepIDs(json.RawMessage(raw), 1); err == nil {
			t.Fatal("missing or invalid host IDs caused invented fallback", raw)
		}
	}
	raw := json.RawMessage(`{"new_step_ids":["` + first + `","` + second + `"]}`)
	ids, err := autopilotProductNewStepIDs(raw, 2)
	if err != nil || len(ids) != 2 || ids[0] != first || ids[1] != second {
		t.Fatal("host-issued identity and ordering were not copied", ids, err)
	}
	if _, err := autopilotProductNewStepIDs(raw, 3); err == nil {
		t.Fatal("an undersized host pool caused invented fallback")
	}
}
