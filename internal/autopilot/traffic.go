package autopilot

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/traffic"
	"github.com/google/uuid"
)

// BindTraffic accepts an owned run link. Attempt traffic requires a separate
// exact-claim binding; neither binding starts an executor or advertises a tool.
func (s *TaskService) BindTraffic(ctx context.Context, taskID, resourceID string, credentialRefs []string) (context.Context, error) {
	return s.bindTraffic(ctx, taskID, resourceID, "", credentialRefs, nil)
}

func (s *TaskService) bindTraffic(ctx context.Context, taskID, resourceID, claimID string, credentialRefs []string, attemptRoot context.Context) (context.Context, error) {
	if s.budgets == nil || !validID(resourceID) {
		return nil, public(contract.ErrInvalid)
	}
	v, err := s.Get(ctx, taskID)
	if err != nil {
		return nil, err
	}
	ref, err := s.boundTrafficPolicy(ctx, &v.Document, resourceID, claimID)
	if err != nil {
		return nil, public(err)
	}
	loadPolicy := s.trafficPolicyReader(taskID)
	frozen, err := loadPolicy(ctx, ref)
	if err != nil {
		return nil, public(err)
	}
	if claimID != "" {
		current := frozen
		if v.Document.Task.ApprovedConstraintsRef != ref {
			current, err = loadPolicy(ctx, v.Document.Task.ApprovedConstraintsRef)
			if err != nil {
				return nil, public(err)
			}
		}
		if !frozen.AllowsTool("triage", "reproduce_finding") || !current.AllowsTool("triage", "reproduce_finding") {
			return nil, public(contract.ErrPermission)
		}
	}
	root := attemptRoot
	if root == nil {
		root, err = s.TaskContext(ctx, taskID)
		if err != nil {
			return nil, err
		}
	}
	refs := append([]string(nil), credentialRefs...)
	s.mu.Lock()
	// A delayed binding must not resurrect a lane after Stop or shutdown.
	if s.closed || root.Err() != nil {
		s.mu.Unlock()
		return nil, public(contract.ErrStopped)
	}
	lane := s.lanes[taskID]
	if lane == nil {
		if len(s.lanes) >= 10000 {
			s.mu.Unlock()
			return nil, public(contract.ErrLimit)
		}
		lane = traffic.New(int(v.Document.Task.Limits.Concurrency), int(v.Document.Task.Limits.Rate))
		s.lanes[taskID] = lane
	}
	s.mu.Unlock()
	check := func(checkCtx context.Context, req *http.Request) (*contract.View, *policy.Policy, error) {
		if root.Err() != nil {
			return nil, nil, public(contract.ErrStopped)
		}
		if s.trafficTaskUncertain(taskID) {
			return nil, nil, public(contract.ErrInterrupted)
		}
		view, err := s.Get(checkCtx, taskID)
		if err != nil {
			return nil, nil, err
		}
		task := view.Document.Task
		if view.Document.ReportSeal != nil {
			return nil, nil, public(contract.ErrConflict)
		}
		if view.StopRequested || task.Epoch != s.epoch || task.State != contract.Running && task.State != contract.WaitingUser || !task.DeadlineAt.After(time.Now()) {
			return nil, nil, public(contract.ErrStopped)
		}
		currentRef, err := s.boundTrafficPolicy(checkCtx, &view.Document, resourceID, claimID)
		if err != nil {
			return nil, nil, public(err)
		}
		if currentRef != ref {
			return nil, nil, public(contract.ErrPermission)
		}
		current, err := loadPolicy(checkCtx, task.ApprovedConstraintsRef)
		if err != nil {
			return nil, nil, public(err)
		}
		if claimID != "" && (!frozen.AllowsTool("triage", "reproduce_finding") || !current.AllowsTool("triage", "reproduce_finding")) {
			return nil, nil, public(contract.ErrPermission)
		}
		if frozen.AuthorizeRequest(req, refs) != nil || current.AuthorizeRequest(req, refs) != nil {
			return nil, nil, public(contract.ErrPermission)
		}
		lane.SetLimitsVersion(task.Revision, int(task.Limits.Concurrency), int(task.Limits.Rate))
		return view, current, nil
	}
	guard := &traffic.HTTPGuard{Context: root, Lane: lane}
	guard.Check = func(checkCtx context.Context, req *http.Request) error { _, _, err := check(checkCtx, req); return err }
	guard.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		_, current, err := check(req.Context(), req)
		if err != nil {
			return err
		}
		if len(via) == 0 || frozen.RedirectMode() != "same_origin" || current.RedirectMode() != "same_origin" || !sameOrigin(via[0], req) {
			return public(contract.ErrPermission)
		}
		return nil
	}
	guard.Admit = func(sendCtx context.Context, req *http.Request) (func(), error) {
		callCtx, finish, err := s.begin(sendCtx)
		if err != nil {
			return nil, err
		}
		// A concurrent claim or result write can change the task revision. No
		// transport has started: recheck both policies and retry only a confirmed
		// conflict with the original permit ID, never an uncertain reservation.
		id := uuid.NewString()
		var permit contract.BudgetPermit
		for retry := 0; retry < 5; retry++ {
			var view *contract.View
			view, _, err = check(callCtx, req)
			if err != nil {
				finish()
				return nil, err
			}
			permit, err = s.budgets.ReserveBudget(callCtx, contract.BudgetRequest{ID: id, TaskID: taskID, TaskRevision: view.Document.Task.Revision, Epoch: s.epoch, Kind: "target", PolicyRef: view.Document.Task.ApprovedConstraintsRef, ResourceID: resourceID, ClaimID: claimID})
			if !errors.Is(err, contract.ErrConflict) {
				break
			}
		}
		if err != nil || !permit.Fresh {
			if errors.Is(err, contract.ErrBudget) || errors.Is(err, contract.ErrStopped) {
				s.retireTask(taskID)
			} else if err == nil || !errors.Is(err, contract.ErrConflict) && !errors.Is(err, contract.ErrPermission) && !errors.Is(err, contract.ErrInvalid) && !errors.Is(err, contract.ErrLimit) {
				// An unknown reservation outcome may already be charged. Do not
				// retry with a new identity or recreate a task execution root.
				s.markTrafficUncertain(taskID)
			}
			finish()
			if err == nil {
				err = contract.ErrConflict
			}
			return nil, public(err)
		}
		return sync.OnceFunc(func() {
			defer finish()
			// Entering transport is the conservative accounting boundary. We do
			// not infer an unsent request from incomplete HTTP trace callbacks.
			if err := s.settleBudget(contract.BudgetSettlement{ID: permit.ID, TaskID: taskID, Epoch: s.epoch, Attempted: true}); err != nil {
				s.markTrafficUncertain(taskID)
			}
		}), nil
	}
	return traffic.WithHTTPGuard(ctx, guard), nil
}

// One binding retains only its last parsed policy. Every lookup still checks
// storage, identity, digest, availability and expiry; failures never use the cache.
func (s *TaskService) trafficPolicyReader(taskID string) func(context.Context, string) (*policy.Policy, error) {
	var mu sync.Mutex
	var ref, digest string
	var parsed *policy.Policy
	return func(ctx context.Context, snapshotID string) (*policy.Policy, error) {
		snapshot, err := s.requireSnapshot(ctx, taskID, snapshotID, "constraints")
		if err != nil {
			return nil, err
		}
		mu.Lock()
		defer mu.Unlock()
		if parsed != nil && ref == snapshot.ID && digest == snapshot.SHA256 {
			return parsed, nil
		}
		p, err := policy.Parse(snapshot.Content)
		if err != nil {
			return nil, contract.ErrInvalid
		}
		ref, digest, parsed = snapshot.ID, snapshot.SHA256, p
		return p, nil
	}
}

func trafficPolicy(doc *contract.Document, resourceID string) (string, error) {
	r, ok := doc.Resources[resourceID]
	if !ok || r.Kind != "run" || r.Status != "reserved" && r.Status != "active" {
		return "", contract.ErrPermission
	}
	a, ok := doc.Actions[r.ActionID]
	if !ok || a.Status != "accepted" && a.Status != "running" && a.Status != "completed" {
		return "", contract.ErrPermission
	}
	for _, d := range doc.Delegations {
		if d.StepID == a.StepID && d.Epoch == doc.Task.Epoch {
			if ref := delegationPolicy(doc, d); ref != "" {
				return ref, nil
			}
		}
	}
	return "", contract.ErrPermission
}

func sameOrigin(a, b *http.Request) bool {
	// The strict policy normalizes default ports and validates authorities. A
	// temporary exact-origin policy avoids a second URL canonicalization rule.
	if a == nil || b == nil || a.URL == nil || b.URL == nil {
		return false
	}
	return policy.SameOrigin(a.URL, b.URL)
}
