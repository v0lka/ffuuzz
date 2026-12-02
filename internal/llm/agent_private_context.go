package llm

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"sync"

	spark "github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/strutil"
)

// Private continuation is kept outside native SDK messages, events and durable
// results. Only an observed, validated provider field may return to the same
// model's exact unfinished assistant/tool chain on the HTTP wire.
type agentPrivateSession struct {
	gate   chan struct{}
	mu     sync.Mutex
	epoch  uint64
	active bool
	origin [32]byte
	chain  []agentPrivateItem
	fields []agentPrivateField
	bytes  int
}

type agentPrivateItem struct {
	hash   [32]byte
	role   string
	callID string
	call   bool
}

type agentPrivateField struct {
	index int
	name  string
	text  string
}

type agentPrivateSnapshot struct {
	epoch  uint64
	owner  bool
	origin [32]byte
	chain  []agentPrivateItem
	fields []agentPrivateField
	bytes  int
}

func newAgentPrivateSession() *agentPrivateSession {
	return &agentPrivateSession{gate: make(chan struct{}, 1)}
}

func (s *agentPrivateSession) acquire(ctx context.Context) (func(), error) {
	select {
	case s.gate <- struct{}{}:
		return func() { <-s.gate }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (s *agentPrivateSession) clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.clearLocked()
}

func (s *agentPrivateSession) clearLocked() {
	s.epoch++
	s.active, s.origin, s.chain, s.fields, s.bytes = false, [32]byte{}, nil, nil, 0
}

func (s *agentPrivateSession) abort(snapshot *agentPrivateSnapshot) {
	if snapshot == nil || !snapshot.owner {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.epoch == snapshot.epoch {
		s.clearLocked()
	}
}

func (s *agentPrivateSession) cancelContinuation(messages []spark.Message) {
	// Cancellation still clears an exact owned continuation, including before
	// admission. Bound this inspection without schema compilation or I/O, and
	// leave an unrelated competing request unable to clear the active owner.
	if len(messages) > 512 {
		return
	}
	bytes := 0
	for _, message := range messages {
		if len(message.ContentBlocks) != 0 || len(message.ToolCalls) > 1 {
			return
		}
		bytes += len(message.Content) + len(message.ToolCallID) + 16
		for _, call := range message.ToolCalls {
			if len(call.Input) > maxAgentTextBytes || len(call.ID) > 128 || len(call.Name) > 64 {
				return
			}
			bytes += len(call.Input) + len(call.ID) + len(call.Name)
		}
		if bytes > maxPromptBytes {
			return
		}
	}
	snapshot, err := s.snapshot(messages)
	if err == nil {
		s.abort(snapshot)
	}
}

func agentPrivateView(messages []spark.Message) ([32]byte, []agentPrivateItem) {
	var system, user string
	foundSystem, foundUser := false, false
	chain := make([]agentPrivateItem, 0, len(messages))
	for _, message := range messages {
		if !foundSystem && (message.Role == "system" || message.Role == "developer") {
			system, foundSystem = message.Content, true
		}
		if !foundUser && message.Role == "user" {
			user, foundUser = message.Content, true
		}
		if message.Role != "assistant" && message.Role != "tool" {
			continue
		}
		calls := make([]struct{ ID, Name, Input string }, 0, len(message.ToolCalls))
		for _, call := range message.ToolCalls {
			calls = append(calls, struct{ ID, Name, Input string }{call.ID, call.Name, string(call.Input)})
		}
		raw, _ := json.Marshal(struct {
			Role       string
			Content    string
			ToolCallID string
			Calls      []struct{ ID, Name, Input string }
		}{message.Role, message.Content, message.ToolCallID, calls})
		item := agentPrivateItem{hash: sha256.Sum256(raw), role: message.Role, callID: message.ToolCallID}
		if len(message.ToolCalls) == 1 {
			item.call, item.callID = true, message.ToolCalls[0].ID
		}
		chain = append(chain, item)
	}
	raw, _ := json.Marshal([2]string{system, user})
	return sha256.Sum256(raw), chain
}

func (s *agentPrivateSession) snapshot(messages []spark.Message) (*agentPrivateSnapshot, error) {
	origin, chain := agentPrivateView(messages)
	s.mu.Lock()
	defer s.mu.Unlock()
	out := &agentPrivateSnapshot{epoch: s.epoch, owner: true, origin: origin, chain: chain}
	if !s.active {
		return out, nil
	}
	// A competing initial request is not the owner of an unfinished chain.
	// Reject it without discarding the active caller's private continuation.
	if origin != s.origin || len(chain) == 0 {
		out.owner = false
		return out, ErrAgentProtocol
	}
	if len(chain) != len(s.chain)+1 {
		return out, agentPrivateGap(chain, s.chain)
	}
	for i, expected := range s.chain {
		if chain[i] != expected {
			return out, agentPrivateGap(chain, s.chain)
		}
	}
	last, reply := s.chain[len(s.chain)-1], chain[len(chain)-1]
	if !last.call || reply.role != "tool" || reply.callID != last.callID {
		return out, ErrAgentProtocol
	}
	out.fields = append([]agentPrivateField(nil), s.fields...)
	out.bytes = s.bytes
	return out, nil
}

func agentPrivateGap(actual, expected []agentPrivateItem) error {
	// Sliding-window compaction may remove an unfinished middle or prefix. Do
	// not attach a partial analysis chain after that loss of model context.
	if len(actual) > 0 && len(actual) < len(expected)+1 && len(expected) > 0 {
		prefix := actual
		if last := actual[len(actual)-1]; last.role == "tool" && last.callID == expected[len(expected)-1].callID {
			prefix = actual[:len(actual)-1]
		}
		matched := 0
		for _, item := range prefix {
			for matched < len(expected) && expected[matched] != item {
				matched++
			}
			if matched == len(expected) {
				return ErrAgentProtocol
			}
			matched++
		}
		if len(prefix) > 0 && prefix[len(prefix)-1] == expected[len(expected)-1] {
			return ErrContextLimit
		}
	}
	return ErrAgentProtocol
}

func (s *agentPrivateSession) commit(snapshot *agentPrivateSnapshot, state *sdkAgentCallState) error {
	if snapshot == nil || !snapshot.owner {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.epoch != snapshot.epoch {
		return ErrAgentProtocol
	}
	if len(state.message.ToolCalls) == 0 || state.message.ToolCalls[0].Name == "finish" {
		s.clearLocked()
		return nil
	}
	if state.privateText == "" && !s.active {
		return nil
	}
	if len(snapshot.chain) >= 512 || snapshot.bytes+len(state.privateText) > maxPromptBytes {
		return ErrContextLimit
	}
	message := state.message
	// Native memory reconstructs assistant Thought with this exact trailing
	// trim. Bind that known SDK projection without rewriting model output.
	message.Content = strings.TrimRight(message.Content, strutil.InvisibleTrimSet)
	_, response := agentPrivateView([]spark.Message{message})
	if len(response) != 1 || !response[0].call {
		return ErrAgentProtocol
	}
	s.active, s.origin = true, snapshot.origin
	s.chain = append(append([]agentPrivateItem(nil), snapshot.chain...), response[0])
	s.fields = append([]agentPrivateField(nil), snapshot.fields...)
	s.bytes = snapshot.bytes + len(state.privateText)
	if state.privateText != "" {
		s.fields = append(s.fields, agentPrivateField{index: len(snapshot.chain), name: state.privateField, text: state.privateText})
	}
	return nil
}

func (s *sdkAgentCallState) capturePrivateReasoning(message map[string]any) error {
	var content, reasoning string
	for _, name := range []string{"reasoning_content", "reasoning"} {
		value := message[name]
		if value == nil {
			continue
		}
		text, ok := value.(string)
		if !ok || !validAgentText(text, maxAgentTextBytes) {
			return ErrAgentProtocol
		}
		if name == "reasoning_content" {
			content = text
		} else {
			reasoning = text
		}
	}
	if content != "" && reasoning != "" && content != reasoning {
		return ErrAgentProtocol
	}
	if strings.TrimSpace(content) != "" {
		s.privateField, s.privateText = "reasoning_content", content
	} else if strings.TrimSpace(reasoning) != "" {
		s.privateField, s.privateText = "reasoning", reasoning
	}
	return nil
}

// Forecast escaped strings and SDK envelope overhead before reserving model
// work. The transport checks the exact encoded body again after conversion.
// Tool argument strings and private text can expand substantially when escaped.
func agentPrivateWireFits(request spark.ChatRequest, snapshot *agentPrivateSnapshot) bool {
	quoted := func(value string) int {
		raw, _ := json.Marshal(value)
		return len(raw)
	}
	bytes := 2048
	for _, message := range request.Messages {
		bytes += 256 + quoted(message.Content) + quoted(message.ToolCallID)
		for _, call := range message.ToolCalls {
			bytes += 256 + quoted(call.ID) + quoted(call.Name) + quoted(string(call.Input))
		}
		if bytes > maxSDKRequestBytes {
			return false
		}
	}
	for _, tool := range request.Tools {
		bytes += 256 + quoted(tool.Name) + quoted(tool.Description) + len(tool.InputSchema)
		if bytes > maxSDKRequestBytes {
			return false
		}
	}
	for _, field := range snapshot.fields {
		bytes += 64 + quoted(field.text)
		if bytes > maxSDKRequestBytes {
			return false
		}
	}
	return bytes <= maxSDKRequestBytes
}

// Recheck the exact SDK-produced wire chain before adding provider-private
// fields. Existing or caller-supplied reasoning never grants provenance.
func (s *sdkAgentCallState) injectPrivateReasoning(fields map[string]json.RawMessage) error {
	if s.privateSnapshot == nil || len(s.privateSnapshot.fields) == 0 {
		return nil
	}
	var rawMessages []map[string]json.RawMessage
	if json.Unmarshal(fields["messages"], &rawMessages) != nil {
		return ErrAgentProtocol
	}
	messages := make([]spark.Message, len(rawMessages))
	positions := make([]int, 0, len(rawMessages))
	for i, raw := range rawMessages {
		var role, content, toolID string
		if json.Unmarshal(raw["role"], &role) != nil {
			return ErrAgentProtocol
		}
		if value := raw["content"]; len(value) != 0 && string(value) != "null" && json.Unmarshal(value, &content) != nil {
			return ErrAgentProtocol
		}
		if value := raw["tool_call_id"]; len(value) != 0 && json.Unmarshal(value, &toolID) != nil {
			return ErrAgentProtocol
		}
		message := spark.Message{Role: role, Content: content, ToolCallID: toolID}
		if value := raw["tool_calls"]; len(value) != 0 && string(value) != "null" {
			var calls []struct {
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			}
			if json.Unmarshal(value, &calls) != nil || len(calls) > 1 {
				return ErrAgentProtocol
			}
			for _, call := range calls {
				message.ToolCalls = append(message.ToolCalls, spark.ToolCall{ID: call.ID, Name: call.Function.Name, Input: json.RawMessage(call.Function.Arguments)})
			}
		}
		messages[i] = message
		delete(raw, "reasoning")
		delete(raw, "reasoning_content")
		if role == "assistant" || role == "tool" {
			positions = append(positions, i)
		}
	}
	origin, chain := agentPrivateView(messages)
	snapshot := s.privateSnapshot
	if origin != snapshot.origin || len(chain) != len(snapshot.chain) {
		return ErrAgentProtocol
	}
	for i, item := range chain {
		if item != snapshot.chain[i] {
			return ErrAgentProtocol
		}
	}
	for _, field := range snapshot.fields {
		if field.index < 0 || field.index >= len(positions) || chain[field.index].role != "assistant" {
			return ErrAgentProtocol
		}
		encoded, _ := json.Marshal(field.text)
		rawMessages[positions[field.index]][field.name] = encoded
	}
	encoded, err := json.Marshal(rawMessages)
	if err != nil {
		return ErrAgentProtocol
	}
	fields["messages"] = encoded
	return nil
}
