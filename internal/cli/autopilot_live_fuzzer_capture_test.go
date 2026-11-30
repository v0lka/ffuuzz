package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"ffuuzz/internal/autopilot/roles"
)

// Explicit opt-in capture of public typed identities only. No summaries,
// questions, private reasoning, authorization or saved HTTP payload is retained.
func autopilotLiveCaptureFuzzer(request, response []byte, index int64) error {
	dir := os.Getenv("FFUUZZ_LIVE_REPORTER_DIAGNOSTIC_DIR")
	if dir == "" {
		return nil
	}
	var sent struct {
		Tools    []struct{ Function struct{ Name string } }
		Messages []struct{ Role, Content string }
	}
	if json.Unmarshal(request, &sent) != nil {
		return nil
	}
	active := false
	for _, t := range sent.Tools {
		active = active || t.Function.Name == "get_mutation_catalog"
	}
	if !active {
		return nil
	}
	var reply struct {
		Choices []struct {
			Message struct {
				ToolCalls []struct {
					Function struct{ Name, Arguments string }
				} `json:"tool_calls"`
			}
		}
	}
	if json.Unmarshal(response, &reply) != nil || len(reply.Choices) != 1 || len(reply.Choices[0].Message.ToolCalls) != 1 {
		return nil
	}
	call := reply.Choices[0].Message.ToolCalls[0]
	if call.Function.Name != "finish" {
		return nil
	}
	result, err := roles.ParseNativeResult("fuzzer", call.Function.Arguments)
	if err != nil {
		return nil
	}
	data, err := roles.DecodeData("fuzzer", result.Data)
	if err != nil {
		return err
	}
	var refs json.RawMessage
	for _, m := range sent.Messages {
		if m.Role != "tool" {
			continue
		}
		a, b := strings.IndexByte(m.Content, '{'), strings.LastIndexByte(m.Content, '}')
		if a < 0 || b < a {
			continue
		}
		var tool struct {
			References json.RawMessage `json:"result_references"`
		}
		if json.Unmarshal([]byte(m.Content[a:b+1]), &tool) == nil && len(tool.References) > 0 {
			refs = tool.References
		}
	}
	// Project references through the closed data type to discard unknown content.
	var observed roles.FuzzerData
	if len(refs) > 0 {
		_ = json.Unmarshal(refs, &observed)
		var wire struct {
			Refs []string `json:"background_operation_refs"`
		}
		if json.Unmarshal(refs, &wire) == nil {
			observed.OperationRefs = wire.Refs
		}
	}
	record := struct {
		HostValidationObserved bool             `json:"host_validation_observed"`
		Outcome                string           `json:"outcome"`
		Candidate              any              `json:"candidate_data"`
		Observed               roles.FuzzerData `json:"observed_result_references"`
	}{false, result.Outcome, data, observed}
	raw, err := json.Marshal(record)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(filepath.Join(dir, fmt.Sprintf("fuzzer-finish-%d.json", index)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := file.Write(raw)
	closeErr := file.Close()
	if writeErr != nil {
		return writeErr
	}
	return closeErr
}
