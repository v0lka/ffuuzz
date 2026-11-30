package autopilot

import (
	"bytes"
	"context"
	"encoding/json"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/autopilot/roles"
	"github.com/v0lka/sp4rk/tools"
)

type fuzzerTool struct {
	tools.BaseTool
	execute func(context.Context, json.RawMessage) (any, error)
}

func (t *fuzzerTool) Execute(ctx context.Context, raw json.RawMessage) (tools.ToolResult, error) {
	value, err := t.execute(ctx, raw)
	if err != nil {
		return tools.ToolResult{}, err
	}
	encoded, err := json.Marshal(value)
	if err != nil || len(encoded) > 32<<10 {
		return tools.ToolResult{}, contract.ErrLimit
	}
	return tools.ToolResult{Content: string(encoded)}, nil
}

func decodeFuzzer(raw json.RawMessage, target any) error {
	if _, err := roles.ParseToolJSON(raw); err != nil {
		return contract.ErrInvalid
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(target) != nil {
		return contract.ErrInvalid
	}
	return nil
}

func (h *FuzzerHost) Tools(ctx context.Context, binding RoleBinding) ([]tools.Tool, error) {
	if _, _, err := h.state(ctx, binding); err != nil {
		return nil, err
	}
	result := []tools.Tool{}
	add := func(name string, write bool, schema string, execute func(context.Context, json.RawMessage) (any, error)) {
		group := tools.GroupRemoteRead
		if write {
			group = tools.GroupRemoteWrite
		}
		result = append(result, &fuzzerTool{BaseTool: tools.BaseTool{ToolName: name, ToolDescription: "Operate only on this step's frozen draft and exact owned campaign/run. Acceptance is not execution completion.", ToolGroup: group, Policy: tools.PolicyAlwaysAllow, Schema: json.RawMessage(schema)}, execute: execute})
	}
	empty := `{"type":"object","properties":{},"additionalProperties":false}`
	checkEmpty := func(raw json.RawMessage) error { var req struct{}; return decodeFuzzer(raw, &req) }
	add("get_mutation_catalog", false, `{"type":"object","properties":{"offset":{"type":"integer","minimum":0,"maximum":64},"limit":{"type":"integer","minimum":1,"maximum":4}},"additionalProperties":false}`, func(ctx context.Context, raw json.RawMessage) (any, error) {
		request := struct {
			Offset int `json:"offset"`
			Limit  int `json:"limit"`
		}{Limit: 4}
		if err := decodeFuzzer(raw, &request); err != nil {
			return nil, err
		}
		if request.Offset < 0 || request.Offset > 64 || request.Limit < 1 || request.Limit > 4 {
			return nil, contract.ErrInvalid
		}
		info, err := h.ports.Input(ctx, binding)
		if err != nil {
			return nil, err
		}
		if !fuzzerRefs(info.OperationRefs) || len(info.Operations) > 64 {
			return nil, contract.ErrInvalid
		}
		total := len(info.Operations)
		offset := min(request.Offset, total)
		end := min(offset+request.Limit, total)
		info.Operations = append([]FuzzerOperationInfo{}, info.Operations[offset:end]...)
		if info.MutationCatalog == nil {
			info.MutationCatalog = map[string][]string{}
		}
		if info.MissingInputs == nil {
			info.MissingInputs = []string{}
		}
		return struct {
			Input      FuzzerInputInfo `json:"input"`
			Categories []string        `json:"mutation_categories"`
			Total      int             `json:"total"`
			NextOffset int             `json:"next_offset"`
		}{info, []string{"path_query", "headers", "json_body", "params"}, total, end}, nil
	})
	add("validate_campaign_draft", false, fuzzerDraftSchema, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var req FuzzerDraftRequest
		if err := decodeFuzzer(raw, &req); err != nil {
			return nil, err
		}
		state, err := h.freeze(ctx, binding, req)
		if err != nil {
			return nil, err
		}
		return struct {
			Valid         bool     `json:"valid"`
			Digest        string   `json:"draft_sha256"`
			OperationRefs []string `json:"operation_refs"`
		}{true, state.DraftSHA256, state.OperationRefs}, nil
	})
	add("create_campaign", true, empty, func(ctx context.Context, raw json.RawMessage) (any, error) {
		if err := checkEmpty(raw); err != nil {
			return nil, err
		}
		return h.create(ctx, binding)
	})
	add("start_campaign", true, empty, func(ctx context.Context, raw json.RawMessage) (any, error) {
		if err := checkEmpty(raw); err != nil {
			return nil, err
		}
		return h.start(ctx, binding)
	})
	add("get_campaign_status", false, empty, func(ctx context.Context, raw json.RawMessage) (any, error) {
		if err := checkEmpty(raw); err != nil {
			return nil, err
		}
		_, state, err := h.state(ctx, binding)
		if err != nil {
			return nil, err
		}
		if state.CreateOperationID == "" {
			return nil, contract.ErrNotFound
		}
		op, err := h.ports.Operation(ctx, state.CreateOperationID)
		if err == nil {
			err = h.settleCreate(ctx, binding, op)
		}
		return op, err
	})
	add("get_campaign_run", false, empty, func(ctx context.Context, raw json.RawMessage) (any, error) {
		if err := checkEmpty(raw); err != nil {
			return nil, err
		}
		op, run, err := h.observe(ctx, binding, false)
		refs, refsErr := h.resultReferences(ctx, binding)
		if err == nil {
			err = refsErr
		}
		return struct {
			Operation  FuzzerOperation        `json:"operation"`
			Run        FuzzerRun              `json:"run"`
			References fuzzerResultReferences `json:"result_references"`
		}{op, run, refs}, err
	})
	add("wait_campaign_run", false, empty, func(ctx context.Context, raw json.RawMessage) (any, error) {
		if err := checkEmpty(raw); err != nil {
			return nil, err
		}
		wait, cancel := context.WithTimeout(ctx, h.options.MaxWait)
		defer cancel()
		op, run, err := h.observe(wait, binding, true)
		refs, refsErr := h.resultReferences(ctx, binding)
		if err == nil {
			err = refsErr
		}
		return struct {
			Operation  FuzzerOperation        `json:"operation"`
			Run        FuzzerRun              `json:"run"`
			References fuzzerResultReferences `json:"result_references"`
		}{op, run, refs}, err
	})
	add("list_findings", false, `{"type":"object","properties":{"offset":{"type":"integer","minimum":0,"maximum":1000000},"limit":{"type":"integer","minimum":1,"maximum":16}},"required":["offset","limit"],"additionalProperties":false}`, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var req struct {
			Offset int `json:"offset"`
			Limit  int `json:"limit"`
		}
		if decodeFuzzer(raw, &req) != nil || req.Offset < 0 || req.Offset > 1_000_000 || req.Limit < 1 || req.Limit > 16 {
			return nil, contract.ErrInvalid
		}
		_, state, err := h.state(ctx, binding)
		if err != nil {
			return nil, err
		}
		if state.RunID == "" {
			return nil, contract.ErrNotFound
		}
		page, err := h.ports.Findings(ctx, state.CampaignID, state.RunID, req.Offset, req.Limit)
		if err == nil && (!fuzzerRefs(page.FindingRefs) || page.Offset != req.Offset || len(page.FindingRefs) > req.Limit || page.More && page.NextOffset <= req.Offset) {
			return nil, contract.ErrInvalid
		}
		return page, err
	})
	add("stop_campaign", true, empty, func(ctx context.Context, raw json.RawMessage) (any, error) {
		if err := checkEmpty(raw); err != nil {
			return nil, err
		}
		_, state, err := h.state(ctx, binding)
		if err != nil {
			return nil, err
		}
		if state.RunID == "" {
			return nil, contract.ErrNotFound
		}
		err = h.ports.Stop(ctx, state.CampaignID, state.RunID)
		return struct {
			Requested bool `json:"requested"`
		}{err == nil}, err
	})
	return result, nil
}

const fuzzerDraftSchema = `{"type":"object","properties":{"operation_refs":{"type":"array","minItems":1,"maxItems":64,"items":{"type":"string","format":"uuid"}},"max_tests":{"type":"integer","minimum":1},"workers":{"type":"integer","minimum":1},"rps":{"type":"integer","minimum":1},"duration_seconds":{"type":"integer","minimum":1},"mutation_categories":{"type":"array","minItems":1,"maxItems":4,"description":"Use only requested categories: params=query/form parameters; path_query=URL path and query; headers=request headers; json_body=JSON body.","items":{"type":"string","enum":["path_query","headers","json_body","params"]}}},"required":["operation_refs","max_tests","workers","rps","duration_seconds","mutation_categories"],"additionalProperties":false}`
