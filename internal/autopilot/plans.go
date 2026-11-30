package autopilot

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"reflect"
	"time"
	"unicode/utf8"

	"ffuuzz/internal/autopilot/contract"
)

type PutPlanRequest struct {
	Command
	Plan contract.Plan
}

func (s *TaskService) PutPlan(ctx context.Context, req PutPlanRequest) (contract.Receipt, error) {
	return s.putPlan(ctx, req, func(doc *contract.Document) error {
		return admitPlanningIntent(doc, req.Plan, "")
	})
}

// The Planner supplies a decision fence inside the same CAS as plan acceptance.
// Trusted legacy callers retain the ordinary PutPlan contract.
func (s *TaskService) putPlan(ctx context.Context, req PutPlanRequest, admit func(*contract.Document) error) (contract.Receipt, error) {
	return s.mutate(ctx, req.Command, "plan_accepted", req.Plan, false, func(doc *contract.Document) (string, error) {
		if admit != nil {
			if err := admit(doc); err != nil {
				return "", err
			}
		}
		if req.Plan.Version != doc.Task.PlanVersion+1 {
			return "", contract.ErrConflict
		}
		if len(doc.Plans) >= contract.MaxPlans || req.Plan.Version > 1 && doc.Task.Usage.Replans >= doc.Task.Limits.Replans {
			return "", contract.ErrLimit
		}
		if doc.Task.State != contract.Planning && doc.Task.State != contract.Ready && doc.Task.State != contract.Running {
			return "", contract.ErrConflict
		}
		for _, d := range doc.Delegations {
			if d.Status == "running" {
				return "", contract.ErrConflict
			}
		}
		if err := validatePlan(req.Plan, doc); err != nil {
			return "", err
		}
		if _, err := s.loadPolicy(ctx, doc.Task.ID, req.Plan.ConstraintsRef); err != nil {
			return "", err
		}
		if req.Plan.InputVersion < 0 || req.Plan.InputVersion > 1 {
			return "", contract.ErrInvalid
		}
		if req.Plan.InputVersion == 1 {
			if err := s.validatePlannerInputs(ctx, doc, req.Plan); err != nil {
				return "", err
			}
		}
		// Immutable plans retain their initial status; mutable execution lives in Steps.
		plan := req.Plan
		plan.Steps = append([]contract.Step(nil), req.Plan.Steps...)
		for i := range plan.Steps {
			step := plan.Steps[i]
			step.Status = "pending"
			plan.Steps[i] = step
			if _, found := doc.Steps[step.ID]; !found {
				doc.Steps[step.ID] = step
			}
		}
		doc.Plans = append(doc.Plans, plan)
		doc.Task.PlanVersion, doc.Task.ConstraintsRef = plan.Version, plan.ConstraintsRef
		if plan.Version > 1 {
			doc.Task.Usage.Replans++
		}
		if doc.Task.State == contract.Planning {
			doc.Task.State = contract.Ready
		}
		return doc.Task.ID, nil
	})
}

func validatePlan(plan contract.Plan, doc *contract.Document) error {
	return validateContinuationPlan(plan, doc, nil)
}

// Only ContinueStep supplies this private replacement proof. Model proposals
// retain immutable identities and the ordinary prohibition on cloning work.
func validateContinuationPlan(plan contract.Plan, doc *contract.Document, replacements map[string]string) error {
	if !validID(plan.ConstraintsRef) || len(plan.Steps) == 0 || len(plan.Steps) > contract.MaxSteps {
		return contract.ErrInvalid
	}
	steps := make(map[string]contract.Step, len(plan.Steps))
	newCount := 0
	for _, step := range plan.Steps {
		if stepContinued(doc, step.ID) {
			return contract.ErrConflict
		}
		if !validID(step.ID) || !bounded(step.Objective, 4096) || !validRole(step.Role) || !objectJSON(step.Input, 32<<10) || len(step.DependsOn) > contract.MaxSteps || step.Status != "" && step.Status != "pending" {
			return contract.ErrInvalid
		}
		if _, exists := steps[step.ID]; exists {
			return contract.ErrInvalid
		}
		step.Status = "pending"
		if old, exists := doc.Steps[step.ID]; exists {
			old.Status = "pending"
			if !sameStep(old, step) {
				return contract.ErrConflict
			}
		} else {
			for id, old := range doc.Steps {
				if stepContinued(doc, id) {
					continue
				}
				if _, accepted := findDelegation(doc, id); !accepted {
					continue
				}
				candidate := step
				candidate.ID, candidate.Status = old.ID, "pending"
				old.Status = "pending"
				if sameStep(old, candidate) && replacements[old.ID] != step.ID {
					return contract.ErrConflict
				}
			}
			newCount++
		}
		steps[step.ID] = step
	}
	if len(doc.Steps)+newCount > contract.MaxSteps {
		return contract.ErrLimit
	}
	for id, old := range doc.Steps {
		if old.Required && old.Status != "completed" && !obligationSuperseded(doc, id) && !stepContinued(doc, id) && replacements[id] == "" {
			if _, exists := steps[id]; !exists {
				return contract.ErrConflict
			}
		}
	}
	state := map[string]int{}
	var visit func(string) bool
	visit = func(id string) bool {
		if state[id] == 1 {
			return false
		}
		if state[id] == 2 {
			return true
		}
		state[id] = 1
		seen := map[string]bool{}
		for _, dep := range steps[id].DependsOn {
			if seen[dep] {
				return false
			}
			seen[dep] = true
			if _, exists := steps[dep]; !exists {
				return false
			}
			if !visit(dep) {
				return false
			}
		}
		state[id] = 2
		return true
	}
	for id := range steps {
		if !visit(id) {
			return contract.ErrInvalid
		}
	}
	return nil
}

func sameStep(a, b contract.Step) bool {
	x, xerr := canonicalJSON(a.Input)
	y, yerr := canonicalJSON(b.Input)
	if xerr != nil || yerr != nil {
		return false
	}
	a.Input, b.Input = nil, nil
	return reflect.DeepEqual(a, b) && bytes.Equal(x, y)
}

func objectJSON(raw json.RawMessage, limit int) bool {
	if len(raw) == 0 || len(raw) > limit {
		return false
	}
	if _, err := canonicalJSON(raw); err != nil {
		return false
	}
	var obj map[string]json.RawMessage
	return json.Unmarshal(raw, &obj) == nil && obj != nil
}

func validRole(role string) bool {
	return role == "recon" || role == "fuzzer" || role == "triage" || role == "reporter"
}

type StartRequest struct {
	Command
	PlanVersion    int64
	ConstraintsRef string
}

func (s *TaskService) Start(ctx context.Context, req StartRequest) (contract.Receipt, error) {
	var deadline time.Time
	receipt, err := s.mutate(ctx, req.Command, "task_started", struct {
		Version     int64
		Constraints string
	}{req.PlanVersion, req.ConstraintsRef}, false, func(doc *contract.Document) (string, error) {
		if doc.Task.State != contract.Ready || req.PlanVersion != doc.Task.PlanVersion || req.ConstraintsRef != doc.Task.ConstraintsRef {
			return "", contract.ErrConflict
		}
		if workspaceUnappliedMessages(doc) {
			return "", contract.ErrConflict
		}
		for _, revision := range doc.GoalRevisions {
			if revision.PlanVersion >= req.PlanVersion {
				return "", contract.ErrConflict
			}
		}
		if _, err := s.loadPolicy(ctx, doc.Task.ID, req.ConstraintsRef); err != nil {
			return "", err
		}
		for _, plan := range doc.Plans {
			if plan.Version == req.PlanVersion && plan.InputVersion == 1 {
				if err := s.validatePlannerInputs(ctx, doc, plan); err != nil {
					return "", err
				}
			}
		}
		now := time.Now().UTC()
		doc.Task.ApprovedConstraintsRef = req.ConstraintsRef
		doc.ConstraintHistory = append(doc.ConstraintHistory, req.ConstraintsRef)
		doc.Task.State, doc.Task.StartedAt, doc.Task.DeadlineAt = contract.Running, now, now.Add(time.Duration(doc.Task.Limits.DurationSeconds)*time.Second)
		deadline = doc.Task.DeadlineAt
		return doc.Task.ID, nil
	})
	if err == nil && !deadline.IsZero() {
		s.mu.Lock()
		s.generation++
		if root, found := s.tasks[req.TaskID]; found {
			root.cancel()
			delete(s.tasks, req.TaskID)
		}
		s.mu.Unlock()
	}
	return receipt, err
}

// canonicalJSON preserves integers and rejects duplicate keys before accepting
// raw input identity. Decoding float64 would merge distinct large integers.
func canonicalJSON(raw []byte) ([]byte, error) {
	if !utf8.Valid(raw) {
		return nil, contract.ErrInvalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var value func(int) (any, error)
	value = func(depth int) (any, error) {
		if depth > 32 {
			return nil, contract.ErrInvalid
		}
		token, err := d.Token()
		if err != nil {
			return nil, err
		}
		delim, composite := token.(json.Delim)
		if !composite {
			return token, nil
		}
		switch delim {
		case '{':
			out := map[string]any{}
			for d.More() {
				keyToken, e := d.Token()
				if e != nil {
					return nil, e
				}
				key, ok := keyToken.(string)
				if !ok {
					return nil, contract.ErrInvalid
				}
				if _, exists := out[key]; exists {
					return nil, contract.ErrInvalid
				}
				v, e := value(depth + 1)
				if e != nil {
					return nil, e
				}
				out[key] = v
			}
			end, e := d.Token()
			if e != nil || end != json.Delim('}') {
				return nil, contract.ErrInvalid
			}
			return out, nil
		case '[':
			out := []any{}
			for d.More() {
				v, e := value(depth + 1)
				if e != nil {
					return nil, e
				}
				out = append(out, v)
			}
			end, e := d.Token()
			if e != nil || end != json.Delim(']') {
				return nil, contract.ErrInvalid
			}
			return out, nil
		}
		return nil, contract.ErrInvalid
	}
	v, err := value(0)
	if err != nil {
		return nil, err
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, contract.ErrInvalid
	}
	return json.Marshal(v)
}
