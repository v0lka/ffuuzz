package autopilot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"ffuuzz/internal/autopilot/contract"
	"github.com/google/uuid"
	spark "github.com/v0lka/sp4rk/llm"
)

func TestPlannerIssuedStepProjectionFitsExactGuidanceBatchesWithoutLoss(t *testing.T) {
	var expected []contract.Message
	var refs, issued []string
	var batches [][]contract.Message
	var calls atomic.Int32
	f, planner, children, selected := plannerRuntimeFixture(t, factoryCaller(func(_ context.Context, request spark.ChatRequest) (*spark.ChatResponse, error) {
		call := calls.Add(1)
		if call > 2 {
			return nil, errors.New("guidance sizing caused repeated inference")
		}
		for index := len(request.Messages) - 1; index >= 0; index-- {
			message := request.Messages[index]
			if message.Role != "user" {
				continue
			}
			var boundary struct {
				Messages   []contract.Message `json:"user_messages"`
				InputRefs  []string           `json:"input_refs"`
				NewStepIDs []string           `json:"new_step_ids"`
			}
			if len(message.Content) > 32<<10 || json.Unmarshal([]byte(message.Content), &boundary) != nil || len(boundary.Messages) == 0 || len(boundary.Messages) > 16 || !reflect.DeepEqual(boundary.InputRefs, refs) || !reflect.DeepEqual(boundary.NewStepIDs, issued) {
				return nil, errors.New("native boundary overflowed or cut mandatory selected/issued identities")
			}
			offset := 0
			for _, batch := range batches {
				offset += len(batch)
			}
			if offset+len(boundary.Messages) > len(expected) || !reflect.DeepEqual(boundary.Messages, expected[offset:offset+len(boundary.Messages)]) {
				return nil, errors.New("native boundary lost, rewrote, reordered or repeated pending guidance")
			}
			batches = append(batches, boundary.Messages)
			return plannerFinish(t, "The exact displayed guidance batch was considered; no task work was dispatched."), nil
		}
		return nil, errors.New("native request has no current user boundary")
	}))
	input, err := f.service.GetSnapshot(context.Background(), f.id, selected)
	if err != nil {
		t.Fatal(err)
	}
	refs = append(refs, selected)
	for len(refs) < 64 {
		copy := *input
		copy.ID = uuid.NewString()
		if err := f.service.PutSnapshot(context.Background(), copy); err != nil {
			t.Fatal(err)
		}
		refs = append(refs, copy.ID)
	}
	if _, err := f.service.SelectInputs(context.Background(), SelectInputsRequest{Command: f.cmd("projection-max-inputs"), InputRefs: refs, ConstraintsRef: f.constraints}); err != nil {
		t.Fatal(err)
	}
	view, err := f.service.Get(context.Background(), f.id)
	if err != nil || len(view.Document.Steps) != 0 {
		t.Fatal("fixture unexpectedly accepted steps before testing the full issued pool", view, err)
	}
	issued = bindPlannerSteps(view).NewIDs
	if len(issued) != 32 {
		t.Fatal("fixture did not expose the complete unused host-issued pool", issued)
	}

	// All fourteen messages fit the historical 28 KiB raw-message cap. Their
	// text remains near 2 KiB, but mandatory 64 input refs and 32 issued IDs make
	// the complete boundary slightly exceed 32 KiB. Only selection of a smaller
	// decision batch can solve this; already selected content cannot be trimmed.
	const count = 14
	const totalRawBytes = (28 << 10) - 16
	for index := range count {
		empty, err := json.Marshal(contract.Message{ID: uuid.NewString(), Kind: "user", Text: ""})
		if err != nil {
			t.Fatal(err)
		}
		bytes := totalRawBytes / count
		if index == count-1 {
			bytes += totalRawBytes % count
		}
		prefix := fmt.Sprintf("guidance-%02d ", index)
		padding := bytes - len(empty) - len(prefix)
		if padding < 1 || padding+len(prefix) > 4096 {
			t.Fatal("invalid bounded guidance padding", padding)
		}
		text := prefix + strings.Repeat("g", padding)
		if _, err := f.service.AddMessage(context.Background(), MessageRequest{Command: f.cmd(fmt.Sprintf("projection-guidance-%02d", index)), Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	view, err = f.service.Get(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	expected = append(expected, view.Document.Messages...)
	rawBytes := 0
	for _, message := range expected {
		raw, _ := json.Marshal(message)
		rawBytes += len(raw)
	}
	if len(expected) != count || rawBytes != totalRawBytes || rawBytes > 28<<10 {
		t.Fatal("fixture did not isolate complete-projection admission from the raw batch cap", len(expected), rawBytes)
	}
	if _, err := plannerBoundaryContext(view, view.Document.Task.GoalVersion, 0, expected); !errors.Is(err, contract.ErrLimit) {
		t.Fatal("all guidance unexpectedly fits beside the mandatory IDs; sizing regression was not exercised", err)
	}

	first, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "projection-first-batch"})
	preparedCollectorExited(t, f)
	if err != nil || first.Status != "completed" || calls.Load() != 1 || len(batches) != 1 || len(batches[0]) == 0 || len(batches[0]) >= len(expected) || children.Load() != 0 {
		t.Fatal("projection failed instead of delivering a bounded first batch", first, err, calls.Load(), len(batches))
	}
	view, err = f.service.Get(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	turn := view.Document.PlannerTurns[first.TurnID]
	shown := make([]string, 0, len(batches[0]))
	for _, message := range batches[0] {
		shown = append(shown, message.ID)
	}
	if len(turn.Decisions) != 1 || !turn.Decisions[0].Acknowledged || !reflect.DeepEqual(turn.Decisions[0].MessageIDs, shown) {
		t.Fatal("decision acknowledgement did not bind its exact displayed message IDs", turn)
	}
	for index, message := range view.Document.Messages {
		if message.ID != expected[index].ID || message.Text != expected[index].Text || message.Applied != (index < len(shown)) {
			t.Fatal("first ACK rewrote guidance or applied an undisplayed message", index, message)
		}
	}
	if !workspaceUnappliedMessages(&view.Document) {
		t.Fatal("the remainder did not stay pending for the next explicit interaction")
	}

	second, err := planner.Run(context.Background(), PlannerRequest{TaskID: f.id, Key: "projection-remaining-guidance"})
	preparedCollectorExited(t, f)
	if err != nil || second.Status != "completed" || second.TurnID == first.TurnID || calls.Load() != 2 || len(batches) != 2 || len(batches[0])+len(batches[1]) != len(expected) || children.Load() != 0 {
		t.Fatal("remaining guidance was lost or replayed instead of delivered once", second, err, calls.Load(), len(batches))
	}
	view, err = f.service.Get(context.Background(), f.id)
	if err != nil {
		t.Fatal(err)
	}
	remaining := []string{}
	for _, message := range batches[1] {
		remaining = append(remaining, message.ID)
	}
	last := view.Document.PlannerTurns[second.TurnID]
	if len(last.Decisions) != 1 || !last.Decisions[0].Acknowledged || !reflect.DeepEqual(last.Decisions[0].MessageIDs, remaining) || workspaceUnappliedMessages(&view.Document) {
		t.Fatal("the remaining exact message batch was not acknowledged", last)
	}
	if view.Document.Task.State != contract.Planning || view.Document.Task.PlanVersion != 0 || !view.Document.Task.StartedAt.IsZero() || len(view.Document.Steps) != 0 || len(view.Document.Delegations) != 0 || len(view.Document.Actions) != 0 || len(view.Document.Resources) != 0 || view.Document.Task.Usage.ChildLaunches != 0 || view.Document.Task.ReportRef != "" {
		t.Fatal("guidance sizing created plan, execution or report authority", view.Document.Task)
	}
	for index, message := range view.Document.Messages {
		if message.ID != expected[index].ID || message.Text != expected[index].Text || !message.Applied {
			t.Fatal("complete guidance history was not retained intact", index, message)
		}
	}
}
