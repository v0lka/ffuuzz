package planner

import (
	"encoding/json"

	spark "github.com/v0lka/sp4rk/llm"
)

// Only packets returned by the trusted Boundary port are eligible. Ordinary
// user text, original goals, tool evidence and model messages are never matched
// by their shape or rewritten as authority.
func (s *decisionState) rememberBoundary(message string) {
	var packet struct {
		GoalVersion  *int64            `json:"goal_version"`
		PlanVersion  *int64            `json:"plan_version"`
		UserMessages []json.RawMessage `json:"user_messages"`
	}
	if json.Unmarshal([]byte(message), &packet) != nil || packet.GoalVersion == nil || packet.PlanVersion == nil || packet.UserMessages == nil {
		return
	}
	guidance := ""
	if len(packet.UserMessages) > 0 {
		raw, _ := json.Marshal(struct {
			UserMessages []json.RawMessage `json:"user_messages"`
		}{packet.UserMessages})
		guidance = string(raw)
	}
	if s.boundaryPackets == nil {
		s.boundaryPackets = make(map[string]string)
	}
	s.boundaryPackets[message] = guidance
	s.latestBoundary = message
}

// Older host authority is superseded by the mandatory fresh boundary. Preserve
// its complete delivered user guidance while omitting duplicated stale refs,
// limits, UUID choices and execution hints from the model's outgoing history.
// The SDK trajectory and durable ACK/message history remain unchanged.
func (s *decisionState) currentAuthorityHistory(messages []spark.Message) []spark.Message {
	latest := -1
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" && messages[i].Content == s.latestBoundary && s.latestBoundary != "" {
			latest = i
			break
		}
	}
	if latest < 0 {
		return messages
	}
	original := -1
	for i, message := range messages {
		if message.Role == "user" && message.Content == s.originalInput && s.originalInput != "" {
			original = i
			break
		}
	}
	out := make([]spark.Message, 0, len(messages))
	for i, message := range messages {
		if i < latest && i != original && message.Role == "user" {
			if guidance, exists := s.boundaryPackets[message.Content]; exists {
				if guidance == "" {
					continue
				}
				message.Content = guidance
			}
		}
		out = append(out, message)
	}
	return out
}
