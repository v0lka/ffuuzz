// Package roles defines the bounded, model-facing contracts for child agents.
package roles

import (
	"bytes"
	"encoding/json"
	"io"
	"reflect"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"ffuuzz/internal/autopilot/contract"
)

const maxRoleBytes = 32 << 10

// Source is an opaque reference resolved by the host. It never names a URL or
// filesystem path. Ownership and snapshot kind are checked by the host resolver.
type Source struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type RoleInput struct {
	Sources             []Source `json:"sources"`
	CompletionCondition string   `json:"completion_condition,omitempty"`
}

type Input struct {
	SchemaVersion  int                `json:"schema_version"`
	TaskID         string             `json:"task_id"`
	PlanVersion    int64              `json:"plan_version"`
	StepID         string             `json:"step_id"`
	RoleID         string             `json:"role_id"`
	Objective      string             `json:"objective"`
	TaskGoal       string             `json:"task_goal,omitempty"`
	ConstraintsRef string             `json:"constraints_ref"`
	Input          RoleInput          `json:"input"`
	Continuation   *ContinuationInput `json:"continuation,omitempty"`
}

// ContinuationInput is assembled only from trusted user continuation records.
// Clarifications are task data, never scope, permission or execution authority.
type ContinuationInput struct {
	ID                   string          `json:"id"`
	PredecessorStepID    string          `json:"predecessor_step_id"`
	QuestionDelegationID string          `json:"question_delegation_id"`
	Clarifications       []Clarification `json:"clarifications"`
}

type Clarification struct {
	OriginDelegationID string `json:"origin_delegation_id"`
	QuestionID         string `json:"question_id"`
	AnswerID           string `json:"answer_id"`
	Question           string `json:"question"`
	Answer             string `json:"answer"`
}

type SetupDependency struct {
	OperationRef string   `json:"operation_ref"`
	DependsOn    []string `json:"depends_on"`
}

type Coverage struct {
	UsableOperationRefs []string `json:"usable_operation_refs"`
	MissingInputs       []string `json:"missing_inputs"`
}

type ReconData struct {
	OperationRefs     []string          `json:"operation_refs"`
	ExchangeRefs      []string          `json:"exchange_refs"`
	SetupDependencies []SetupDependency `json:"setup_dependencies"`
	Coverage          Coverage          `json:"coverage"`
}

type FuzzerData struct {
	OperationRefs       []string `json:"operation_refs"`
	CampaignRefs        []string `json:"campaign_refs"`
	RunRefs             []string `json:"run_refs"`
	StatisticsRefs      []string `json:"statistics_refs"`
	FindingRefs         []string `json:"finding_refs"`
	CompletionCondition string   `json:"completion_condition"`
	PendingObservation  bool     `json:"pending_observation"`
}

type Assessment struct {
	FindingRef     string   `json:"finding_ref"`
	EvidenceRefs   []string `json:"evidence_refs"`
	Interpretation string   `json:"interpretation"`
}

type TriageData struct {
	FindingRefs  []string     `json:"finding_refs"`
	EvidenceRefs []string     `json:"evidence_refs"`
	AttemptRefs  []string     `json:"attempt_refs"`
	Assessments  []Assessment `json:"assessments"`
}

type Recommendation struct {
	FindingID string `json:"finding_id"`
	Category  string `json:"category"`
	Comment   string `json:"comment"`
}

type ReporterData struct {
	PriorityFindingIDs []string         `json:"priority_finding_ids"`
	Recommendations    []Recommendation `json:"recommendations"`
}

// ParseInput checks the strict wire shape. Valid syntax grants no authority;
// source membership, projections and factual postconditions remain host-owned.
func ParseInput(role string, raw []byte) (*Input, error) {
	var input Input
	if !knownRole(role) || decodeRoleJSON(raw, &input) != nil || input.SchemaVersion != 1 || input.RoleID != role || input.PlanVersion < 1 || !roleID(input.TaskID) || !roleID(input.StepID) || !roleID(input.ConstraintsRef) || !roleText(input.Objective, 4096) || len(input.Input.Sources) == 0 || len(input.Input.Sources) > 64 {
		return nil, contract.ErrInvalid
	}
	if input.TaskGoal != "" && !roleText(input.TaskGoal, 4096) {
		return nil, contract.ErrInvalid
	}
	seen := make(map[Source]bool, len(input.Input.Sources))
	if input.Continuation != nil {
		c := input.Continuation
		if !roleID(c.ID) || !roleID(c.PredecessorStepID) || !roleID(c.QuestionDelegationID) || len(c.Clarifications) == 0 || len(c.Clarifications) > 64 {
			return nil, contract.ErrInvalid
		}
		questions, answers := map[string]bool{}, map[string]bool{}
		for _, item := range c.Clarifications {
			if !roleID(item.OriginDelegationID) || !roleID(item.QuestionID) || !roleID(item.AnswerID) || questions[item.QuestionID] || answers[item.AnswerID] || !roleText(item.Question, 2048) || !roleText(item.Answer, 4096) {
				return nil, contract.ErrInvalid
			}
			questions[item.QuestionID], answers[item.AnswerID] = true, true
		}
	}
	for _, source := range input.Input.Sources {
		if source.Kind != "snapshot" && source.Kind != "step_result" || !roleID(source.ID) || seen[source] {
			return nil, contract.ErrInvalid
		}
		seen[source] = true
	}
	if role == "reporter" && (len(input.Input.Sources) != 1 || input.Input.Sources[0].Kind != "snapshot") {
		return nil, contract.ErrInvalid
	}
	if role == "fuzzer" {
		if input.Input.CompletionCondition == "" {
			input.Input.CompletionCondition = "run_terminal"
		}
		if !completionCondition(input.Input.CompletionCondition) {
			return nil, contract.ErrInvalid
		}
	} else {
		var envelope map[string]json.RawMessage
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(raw, &envelope)
		_ = json.Unmarshal(envelope["input"], &fields)
		if _, present := fields["completion_condition"]; present {
			return nil, contract.ErrInvalid
		}
	}
	return &input, nil
}

func ValidateInput(role string, input *Input) error {
	if input == nil {
		return contract.ErrInvalid
	}
	raw, err := json.Marshal(input)
	if err != nil {
		return contract.ErrInvalid
	}
	_, err = ParseInput(role, raw)
	return err
}

// ParseResult validates the complete JSON candidate from a genuine native
// structured finish or its SDK answer projection. It does not commit completion.
func ParseResult(role, answer string) (*contract.RoleResult, error) {
	var result contract.RoleResult
	if !knownRole(role) || decodeRoleJSON([]byte(answer), &result) != nil || result.SchemaVersion != 1 || !roleText(result.Summary, 4096) || !roleTexts(result.Limitations, 16, 2048) || !roleTexts(result.Questions, 8, 2048) {
		return nil, contract.ErrInvalid
	}
	switch result.Outcome {
	case "ready":
	case "partial":
		if len(result.Limitations) == 0 {
			return nil, contract.ErrInvalid
		}
	case "needs_input":
		if len(result.Questions) == 0 {
			return nil, contract.ErrInvalid
		}
	default:
		return nil, contract.ErrInvalid
	}
	data, err := DecodeData(role, result.Data)
	if err != nil {
		return nil, err
	}
	if fuzzer, ok := data.(*FuzzerData); ok && result.Outcome == "ready" && (len(fuzzer.OperationRefs) == 0 || len(fuzzer.CampaignRefs) == 0 || len(fuzzer.RunRefs) == 0) {
		return nil, contract.ErrInvalid
	}
	return &result, nil
}

func ValidateResult(role string, result *contract.RoleResult) error {
	if result == nil {
		return contract.ErrInvalid
	}
	raw, err := json.Marshal(result)
	if err != nil {
		return contract.ErrInvalid
	}
	_, err = ParseResult(role, string(raw))
	return err
}

// DecodeData returns one of *ReconData, *FuzzerData, *TriageData or
// *ReporterData. Factual reference authorization is deliberately a separate host
// check; recognizing a UUID is never evidence that its resource exists.
func DecodeData(role string, raw json.RawMessage) (any, error) {
	switch role {
	case "recon":
		var data ReconData
		if decodeRoleJSON(raw, &data) != nil || !roleRefs(data.OperationRefs) || !roleRefs(data.ExchangeRefs) || !roleRefs(data.Coverage.UsableOperationRefs) || !roleTexts(data.Coverage.MissingInputs, 64, 2048) || len(data.SetupDependencies) > 64 {
			return nil, contract.ErrInvalid
		}
		for _, dependency := range data.SetupDependencies {
			if !roleID(dependency.OperationRef) || !roleRefs(dependency.DependsOn) {
				return nil, contract.ErrInvalid
			}
		}
		return &data, nil
	case "fuzzer":
		var data FuzzerData
		if decodeRoleJSON(raw, &data) != nil || !roleRefs(data.OperationRefs) || !roleRefs(data.CampaignRefs) || !roleRefs(data.RunRefs) || !roleRefs(data.StatisticsRefs) || !roleRefs(data.FindingRefs) || !completionCondition(data.CompletionCondition) || data.PendingObservation != (data.CompletionCondition == "run_started") {
			return nil, contract.ErrInvalid
		}
		return &data, nil
	case "triage":
		var data TriageData
		if decodeRoleJSON(raw, &data) != nil || !roleRefs(data.FindingRefs) || !roleRefs(data.EvidenceRefs) || !roleRefs(data.AttemptRefs) || len(data.Assessments) > 64 {
			return nil, contract.ErrInvalid
		}
		for _, assessment := range data.Assessments {
			if !roleID(assessment.FindingRef) || !roleRefs(assessment.EvidenceRefs) || !roleText(assessment.Interpretation, 2048) {
				return nil, contract.ErrInvalid
			}
		}
		return &data, nil
	case "reporter":
		var data ReporterData
		if decodeRoleJSON(raw, &data) != nil || !roleRefs(data.PriorityFindingIDs) || len(data.Recommendations) > 16 {
			return nil, contract.ErrInvalid
		}
		for _, recommendation := range data.Recommendations {
			if !roleID(recommendation.FindingID) || !recommendationCategory(recommendation.Category) || !roleText(recommendation.Comment, 2048) {
				return nil, contract.ErrInvalid
			}
		}
		return &data, nil
	default:
		return nil, contract.ErrInvalid
	}
}

func knownRole(role string) bool {
	return role == "recon" || role == "fuzzer" || role == "triage" || role == "reporter"
}

func completionCondition(condition string) bool {
	return condition == "run_terminal" || condition == "run_started"
}

func recommendationCategory(category string) bool {
	switch category {
	case "verify_reproduction", "inspect_diagnostics", "review_error_handling", "collect_inputs", "manual_review":
		return true
	default:
		return false
	}
}

func roleID(id string) bool {
	parsed, err := uuid.Parse(id)
	return err == nil && parsed.String() == id
}

func roleText(text string, limit int) bool {
	return utf8.ValidString(text) && len(text) <= limit && strings.TrimSpace(text) != ""
}

func roleTexts(texts []string, count, limit int) bool {
	if texts == nil || len(texts) > count {
		return false
	}
	for _, text := range texts {
		if !roleText(text, limit) {
			return false
		}
	}
	return true
}

func roleRefs(refs []string) bool {
	if refs == nil || len(refs) > 64 {
		return false
	}
	seen := make(map[string]bool, len(refs))
	for _, ref := range refs {
		if !roleID(ref) || seen[ref] {
			return false
		}
		seen[ref] = true
	}
	return true
}

// decodeRoleJSON rejects duplicate keys and nulls before the struct decoder can
// normalize them, then checks required fields recursively, including nested
// array elements. No payload text is returned in an error.
func decodeRoleJSON(raw []byte, target any) error {
	if len(raw) == 0 || len(raw) > maxRoleBytes || !utf8.Valid(raw) {
		return contract.ErrInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	nodes := 0
	var scan func(int) error
	scan = func(depth int) error {
		nodes++
		if depth > 32 || nodes > 8192 {
			return contract.ErrInvalid
		}
		token, err := decoder.Token()
		if err != nil || token == nil {
			return contract.ErrInvalid
		}
		delimiter, composite := token.(json.Delim)
		if !composite {
			return nil
		}
		switch delimiter {
		case '{':
			seen := make(map[string]bool)
			for decoder.More() {
				keyToken, err := decoder.Token()
				key, ok := keyToken.(string)
				if err != nil || !ok || seen[key] {
					return contract.ErrInvalid
				}
				seen[key] = true
				if err := scan(depth + 1); err != nil {
					return err
				}
			}
			end, err := decoder.Token()
			if err != nil || end != json.Delim('}') {
				return contract.ErrInvalid
			}
		case '[':
			for decoder.More() {
				if err := scan(depth + 1); err != nil {
					return err
				}
			}
			end, err := decoder.Token()
			if err != nil || end != json.Delim(']') {
				return contract.ErrInvalid
			}
		default:
			return contract.ErrInvalid
		}
		return nil
	}
	if scan(0) != nil {
		return contract.ErrInvalid
	}
	if _, err := decoder.Token(); err != io.EOF {
		return contract.ErrInvalid
	}
	decoder = json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(target) != nil || requiredRoleFields(raw, reflect.TypeOf(target).Elem()) != nil {
		return contract.ErrInvalid
	}
	return nil
}

func requiredRoleFields(raw []byte, kind reflect.Type) error {
	if kind == reflect.TypeFor[json.RawMessage]() {
		return nil
	}
	switch kind.Kind() {
	case reflect.Pointer:
		return requiredRoleFields(raw, kind.Elem())
	case reflect.Struct:
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil || fields == nil {
			return contract.ErrInvalid
		}
		known := make(map[string]bool, kind.NumField())
		for i := range kind.NumField() {
			field := kind.Field(i)
			tag := strings.Split(field.Tag.Get("json"), ",")
			name := tag[0]
			known[name] = true
			value, found := fields[name]
			optional := len(tag) > 1 && tag[1] == "omitempty"
			if !found {
				if optional {
					continue
				}
				return contract.ErrInvalid
			}
			if err := requiredRoleFields(value, field.Type); err != nil {
				return err
			}
		}
		for name := range fields {
			if !known[name] {
				return contract.ErrInvalid
			}
		}
	case reflect.Slice:
		var items []json.RawMessage
		if json.Unmarshal(raw, &items) != nil || items == nil || len(items) > 64 {
			return contract.ErrInvalid
		}
		for _, item := range items {
			if err := requiredRoleFields(item, kind.Elem()); err != nil {
				return err
			}
		}
	}
	return nil
}
