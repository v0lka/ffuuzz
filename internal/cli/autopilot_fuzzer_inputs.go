package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"sort"
	"time"

	"ffuuzz/internal/autopilot"
	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/policy"
	"ffuuzz/internal/autopilot/recon"
	"ffuuzz/internal/autopilot/roles"
	"ffuuzz/internal/httputil"
	"ffuuzz/internal/model"
)

type fuzzerSourceRef struct {
	InventoryRef string `json:"inventory_ref"`
	ExecutionRef string `json:"execution_ref"`
	SHA256       string `json:"sha256"`
}

// No request bytes or private paths enter the task document or model context.
// These refs, exact exchange identities and immutable digests fix the selection.
type fuzzerCampaignDraft struct {
	SchemaVersion int                  `json:"schema_version"`
	Config        model.CampaignConfig `json:"config"`
	Sources       []fuzzerSourceRef    `json:"sources"`
	TargetRefs    []string             `json:"target_exchange_refs"`
	SetupRefs     []string             `json:"setup_exchange_refs"`
}

type fuzzerInventory struct {
	ref      fuzzerSourceRef
	manifest *recon.Manifest
	input    *contract.ExecutionInput
}

func fuzzerSHA(raw []byte) string { sum := sha256.Sum256(raw); return hex.EncodeToString(sum[:]) }

func selectedFuzzerInventories(ctx context.Context, service *autopilot.TaskService, binding autopilot.RoleBinding) ([]fuzzerInventory, map[string]bool, error) {
	view, err := service.Get(ctx, binding.TaskID)
	if err != nil {
		return nil, nil, err
	}
	selected := map[string]bool{}
	for _, ref := range view.Document.Task.InputRefs {
		selected[ref] = true
	}
	refs := map[string]bool{}
	allowed := map[string]bool{}
	direct := map[string]bool{}
	for _, source := range binding.Input.Input.Sources {
		if source.Kind == "snapshot" {
			if !selected[source.ID] {
				return nil, nil, contract.ErrPermission
			}
			refs[source.ID] = true
			direct[source.ID] = true
			continue
		}
		delegation, exists := view.Document.Delegations[source.ID]
		if source.Kind != "step_result" || !exists || delegation.Status != "completed" || view.Document.Steps[delegation.StepID].Role != "recon" || delegation.Result == nil || delegation.Execution == nil {
			return nil, nil, contract.ErrPermission
		}
		input, err := roles.ParseInput("recon", delegation.Execution.Input)
		if err != nil || input.TaskID != binding.TaskID || input.StepID != delegation.StepID {
			return nil, nil, contract.ErrPermission
		}
		for _, source := range input.Input.Sources {
			if source.Kind == "snapshot" && selected[source.ID] {
				refs[source.ID] = true
			}
		}
		decoded, err := roles.DecodeData("recon", delegation.Result.Data)
		if err != nil {
			return nil, nil, err
		}
		for _, ref := range decoded.(*roles.ReconData).Coverage.UsableOperationRefs {
			allowed[ref] = true
		}
	}
	ids := []string{}
	for ref := range refs {
		ids = append(ids, ref)
	}
	sort.Strings(ids)
	result := []fuzzerInventory{}
	exchangeCount := 0
	operationCount := 0
	seenRecordings := map[string]bool{}
	for _, id := range ids {
		snapshot, err := service.GetSnapshot(ctx, binding.TaskID, id)
		if err != nil {
			return nil, nil, err
		}
		if snapshot.Kind != "input" || !snapshot.Available || !snapshot.ExpiresAt.After(time.Now()) {
			return nil, nil, contract.ErrExecutionInputsUnavailable
		}
		manifest, err := recon.ParseManifest(snapshot.Content)
		if err != nil {
			return nil, nil, err
		}
		if manifest.TaskID != binding.TaskID || manifest.ExecutionRef == "" {
			return nil, nil, contract.ErrExecutionInputsUnavailable
		}
		private, err := service.GetSnapshot(ctx, binding.TaskID, manifest.ExecutionRef)
		if err != nil {
			return nil, nil, err
		}
		if private.Kind != "execution_input" || !private.Available || !private.ExpiresAt.After(time.Now()) || private.SHA256 != manifest.ExecutionSHA256 {
			return nil, nil, contract.ErrExecutionInputsUnavailable
		}
		input, err := contract.ParseExecutionInput(private.Content)
		if err != nil {
			return nil, nil, err
		}
		if input.TaskID != binding.TaskID || input.InventoryID != id || input.ConstraintsRef != manifest.ConstraintsRef {
			return nil, nil, contract.ErrConflict
		}
		for _, recording := range input.Recordings {
			if seenRecordings[recording.ID] {
				return nil, nil, contract.ErrConflict
			}
			seenRecordings[recording.ID] = true
		}
		exchangeCount += len(manifest.Exchanges)
		operationCount += len(manifest.Operations)
		if exchangeCount > contract.MaxReconExchanges || operationCount > 64 {
			return nil, nil, contract.ErrLimit
		}
		if direct[id] {
			for _, operation := range manifest.Operations {
				if operation.Usable {
					allowed[operation.ID] = true
				}
			}
		}
		result = append(result, fuzzerInventory{fuzzerSourceRef{id, manifest.ExecutionRef, manifest.ExecutionSHA256}, manifest, input})
	}
	if len(result) == 0 {
		return nil, nil, contract.ErrExecutionInputsUnavailable
	}
	return result, allowed, nil
}

// Resolve selected operation identities into an explicit target/setup manifest.
// Scenario prefixes are ordered observed setup; independent requests never
// acquire an implicit setup dependency on their neighbouring captured entries.
func fuzzerSelection(inventories []fuzzerInventory, operationRefs []string) ([]string, []string, []model.RecordingSession, []model.FrozenMutationTarget, string, error) {
	wanted := map[string]bool{}
	for _, ref := range operationRefs {
		wanted[ref] = true
	}
	targets, setup := []string{}, []string{}
	sessions := []model.RecordingSession{}
	mask := []model.FrozenMutationTarget{}
	origin := ""
	for _, inventory := range inventories {
		selectedExchanges := map[string]bool{}
		manifestExchanges := map[string]recon.Exchange{}
		for _, exchange := range inventory.manifest.Exchanges {
			manifestExchanges[exchange.ID] = exchange
		}
		for _, op := range inventory.manifest.Operations {
			if wanted[op.ID] {
				if !op.Usable {
					return nil, nil, nil, nil, "", contract.ErrPermission
				}
				if origin != "" && origin != op.Origin {
					return nil, nil, nil, nil, "", contract.ErrPermission
				}
				origin = op.Origin
				delete(wanted, op.ID)
				for _, ref := range op.ExchangeRefs {
					if manifestExchanges[ref].InScope {
						selectedExchanges[ref] = true
					}
				}
			}
		}
		for _, recording := range inventory.input.Recordings {
			var session model.RecordingSession
			if json.Unmarshal(recording.Session, &session) != nil || session.ID != recording.ID || len(session.Entries) != len(recording.ExchangeIDs) {
				return nil, nil, nil, nil, "", contract.ErrConflict
			}
			last := -1
			for i, id := range recording.ExchangeIDs {
				if selectedExchanges[id] {
					last = i
				}
			}
			if last < 0 {
				continue
			}
			if session.Target.Origin() != origin {
				return nil, nil, nil, nil, "", contract.ErrPermission
			}
			for i, id := range recording.ExchangeIDs {
				fact, exists := manifestExchanges[id]
				if !exists || fact.RecordingID != recording.ID || fact.Sequence != recording.ExchangeSequences[i] {
					return nil, nil, nil, nil, "", contract.ErrConflict
				}
				if session.Kind == model.RecordingScenario && i > last {
					break
				}
				if selectedExchanges[id] {
					targets = append(targets, id)
					mask = append(mask, model.FrozenMutationTarget{RecordingID: recording.ID, ExchangeIndex: i})
				} else if session.Kind == model.RecordingScenario {
					if !fact.InScope {
						return nil, nil, nil, nil, "", contract.ErrPermission
					}
					setup = append(setup, id)
				}
			}
			if session.Kind == model.RecordingScenario {
				session.Entries = session.Entries[:last+1]
				session.EntryCount = len(session.Entries)
			}
			sessions = append(sessions, session)
		}
	}
	if len(wanted) > 0 || len(targets) == 0 {
		return nil, nil, nil, nil, "", contract.ErrPermission
	}
	return targets, setup, sessions, mask, origin, nil
}

func boundRolePolicies(ctx context.Context, service *autopilot.TaskService, binding autopilot.RoleBinding) (*policy.Policy, *policy.Policy, []string, error) {
	view, err := service.Get(ctx, binding.TaskID)
	if err != nil {
		return nil, nil, nil, err
	}
	if view.StopRequested || view.Document.Task.State.Terminal() {
		return nil, nil, nil, contract.ErrStopped
	}
	frozen, err := service.GetSnapshot(ctx, binding.TaskID, binding.Input.ConstraintsRef)
	if err != nil {
		return nil, nil, nil, err
	}
	current, err := service.GetSnapshot(ctx, binding.TaskID, view.Document.Task.ApprovedConstraintsRef)
	if err != nil {
		return nil, nil, nil, err
	}
	if frozen.Kind != "constraints" || current.Kind != "constraints" || !frozen.Available || !current.Available || !frozen.ExpiresAt.After(time.Now()) || !current.ExpiresAt.After(time.Now()) {
		return nil, nil, nil, contract.ErrPermission
	}
	a, err := policy.Parse(frozen.Content)
	if err != nil {
		return nil, nil, nil, err
	}
	b, err := policy.Parse(current.Content)
	if err != nil {
		return nil, nil, nil, err
	}
	var doc struct {
		Credentials []struct {
			Ref string `json:"ref"`
		} `json:"credentials"`
	}
	if json.Unmarshal(frozen.Content, &doc) != nil {
		return nil, nil, nil, contract.ErrInvalid
	}
	var approved struct {
		Credentials []struct {
			Ref string `json:"ref"`
		} `json:"credentials"`
	}
	if json.Unmarshal(current.Content, &approved) != nil {
		return nil, nil, nil, contract.ErrInvalid
	}
	set := map[string]bool{}
	for _, credential := range approved.Credentials {
		set[credential.Ref] = true
	}
	refs := []string{}
	for _, credential := range doc.Credentials {
		if set[credential.Ref] {
			refs = append(refs, credential.Ref)
		}
	}
	return a, b, refs, nil
}

func authorizeFuzzerSessions(sessions []model.RecordingSession, mask []model.FrozenMutationTarget, a, b *policy.Policy, refs []string) error {
	targets := map[model.FrozenMutationTarget]bool{}
	for _, target := range mask {
		targets[target] = true
	}
	for _, session := range sessions {
		for i, exchange := range session.Entries {
			if session.Kind == model.RecordingIndependent && !targets[model.FrozenMutationTarget{RecordingID: session.ID, ExchangeIndex: i}] {
				continue
			}
			req, err := http.NewRequest(exchange.Request.Method, httputil.RequestURL(session.Target.Origin(), exchange.Request.Path, exchange.Request.Query, exchange.Request.ForceQuery), nil)
			if err != nil {
				return contract.ErrPermission
			}
			req.Header = http.Header(exchange.Request.Headers).Clone()
			if a.AuthorizeRequest(req, refs) != nil || b.AuthorizeRequest(req, refs) != nil {
				return contract.ErrPermission
			}
		}
	}
	return nil
}
