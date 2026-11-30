package mutate

import (
	"fmt"
	"slices"

	"ffuuzz/internal/model"
)

// OperatorDefinition describes prerequisites without exposing mutation internals.
type OperatorDefinition struct {
	Name     string   `json:"name"`
	Requires []string `json:"requires,omitempty"`
}

// OperatorCategory is the shared catalog contract consumed by REST and MCP clients.
type OperatorCategory struct {
	ID                  string               `json:"id"`
	Label               string               `json:"label"`
	EnabledField        string               `json:"enabled_field"`
	OperatorsField      string               `json:"operators_field,omitempty"`
	Operators           []OperatorDefinition `json:"operators"`
	Defaults            []string             `json:"default_operators"`
	InferenceDefaults   []string             `json:"inference_operators,omitempty"`
	ExplorationDefaults []string             `json:"exploration_operators,omitempty"`
}

type categoryDefinition struct {
	id, label, enabledField, operatorsField string
	names                                   []string
}

// Names retain their mutator-defined order, preserving seeded operator selection.
var categoryDefinitions = []categoryDefinition{
	{"uri", "Path / Query", "path_query", "uri_operators", allURIOps},
	{"header", "Headers", "headers", "header_operators", allHeaderOps},
	{"json", "JSON Body", "json_body", "json_operators", append(slices.Clone(allJSONOps), "invalid_number")},
	{"param", "Parameters", "params", "param_operators", allParamOps},
	{"primitive", "Primitive Body", "primitive_body", "primitive_operators", allPrimitiveOps},
	{"seq", "Sequence", "sequence", "sequence_operators", SequenceOperators()},
	{"xml", "XML / SOAP", "xml_body", "xml_operators", allXMLOps},
	{"multipart", "Multipart", "multipart_body", "multipart_operators", allMultipartOps},
	{"auth", "Authentication", "auth", "auth_operators", allAuthOps},
	{"cors", "CORS", "cors", "cors_operators", allCORSOps},
	{"encoding", "Encoding", "encoding", "encoding_operators", allEncodingOps},
	{"graphql", "GraphQL", "graphql", "graphql_operators", allGraphQLOps},
	{"grammar", "Grammar", "grammar", "grammar_operators", allGrammarOps},
	{"schema", "Schema-aware boundaries", "schema_aware", "", allSchemaOps},
	{"llm", "LLM JSON string values", "llm.enabled", "", []string{"json_string"}},
}

// Per-operator requirements belong here; transport adapters only serialize them.
var operatorPrerequisites = func() map[string][]string {
	rules := map[string][]string{
		"header:conflicting":  {"allow_malformed_headers"},
		"json:invalid_number": {"allow_malformed_json"},
		"grammar:custom":      {"grammar_bnf"},
		"seq:state_explore":   {"sequence", "dependency_inference", "state_machine"},
	}
	for _, op := range malformedMultipartOps {
		rules["multipart:"+op] = []string{"allow_malformed_multipart"}
	}
	for _, op := range malformedEncodingOps {
		rules["encoding:"+op] = []string{"allow_malformed_encoding"}
	}
	for _, op := range SemanticSeqOps {
		rules["seq:"+op] = []string{"sequence", "dependency_inference"}
	}
	return rules
}()

// Features adapt campaign or pipeline settings to the same prerequisite rules.
type operatorFeatures struct {
	malformedHeaders, malformedJSON, malformedMultipart, malformedEncoding bool
	customGrammar, sequence, inference, exploration                        bool
}

func (f operatorFeatures) permits(requirement string) bool {
	switch requirement {
	case "allow_malformed_headers":
		return f.malformedHeaders
	case "allow_malformed_json":
		return f.malformedJSON
	case "allow_malformed_multipart":
		return f.malformedMultipart
	case "allow_malformed_encoding":
		return f.malformedEncoding
	case "grammar_bnf":
		return f.customGrammar
	case "sequence":
		return f.sequence
	case "dependency_inference":
		return f.inference
	case "state_machine":
		return f.exploration
	}
	return false
}

func operatorNames(category string) []string {
	for _, definition := range categoryDefinitions {
		if definition.id == category {
			return definition.names
		}
	}
	return nil
}

// Empty campaign filters select eligible defaults; explicit filters keep their order.
func selectedOperators(category string, configured []string, features operatorFeatures) []string {
	if len(configured) > 0 {
		return slices.Clone(configured)
	}
	return defaultOperators(category, features)
}

func defaultOperators(category string, features operatorFeatures) []string {
	names := operatorNames(category)
	// Sequence modes have distinct defaults while sharing one complete name catalog.
	if category == "seq" {
		names = AllSeqOps
		if features.inference {
			names = SemanticSeqOps
			if features.exploration {
				names = []string{"state_explore"}
			}
		}
	}
	ops := make([]string, 0, len(names))
	for _, name := range names {
		eligible := true
		for _, requirement := range operatorPrerequisites[category+":"+name] {
			eligible = eligible && features.permits(requirement)
		}
		if eligible {
			ops = append(ops, name)
		}
	}
	return ops
}

// OperatorCatalog preserves the original name-only API with caller-owned slices.
func OperatorCatalog() map[string][]string {
	result := make(map[string][]string, len(categoryDefinitions))
	for _, definition := range categoryDefinitions {
		result[definition.id] = slices.Clone(definition.names)
	}
	return result
}

// OperatorCategories returns independent metadata, including each sequence mode.
func OperatorCategories() []OperatorCategory {
	result := make([]OperatorCategory, 0, len(categoryDefinitions))
	for _, definition := range categoryDefinitions {
		category := OperatorCategory{ID: definition.id, Label: definition.label,
			EnabledField: definition.enabledField, OperatorsField: definition.operatorsField,
			Defaults: defaultOperators(definition.id, operatorFeatures{})}
		for _, name := range definition.names {
			category.Operators = append(category.Operators, OperatorDefinition{Name: name,
				Requires: slices.Clone(operatorPrerequisites[definition.id+":"+name])})
		}
		if definition.id == "seq" {
			category.InferenceDefaults = defaultOperators("seq", operatorFeatures{sequence: true, inference: true})
			category.ExplorationDefaults = defaultOperators("seq", operatorFeatures{sequence: true, inference: true, exploration: true})
		}
		result = append(result, category)
	}
	return result
}

// ValidateOperatorSelections rejects incomplete or ambiguous explicit filters before replay.
func ValidateOperatorSelections(cfg model.MutationConfig) error {
	features := operatorFeatures{malformedHeaders: cfg.AllowMalformedHeaders, malformedJSON: cfg.AllowMalformedJSON,
		malformedMultipart: cfg.AllowMalformedMultipart, malformedEncoding: cfg.AllowMalformedEncoding,
		customGrammar: cfg.GrammarBNF != "", sequence: cfg.Sequence, inference: cfg.DependencyInference, exploration: cfg.StateMachine}
	selections := []struct {
		category string
		names    []string
	}{
		{"uri", cfg.URI}, {"header", cfg.Header}, {"json", cfg.JSON}, {"param", cfg.Param},
		{"primitive", cfg.Primitive}, {"seq", cfg.Seq}, {"xml", cfg.XML}, {"multipart", cfg.Multipart},
		{"auth", cfg.AuthOps}, {"cors", cfg.CORSOps}, {"encoding", cfg.EncodingOps},
		{"graphql", cfg.GraphQLOps}, {"grammar", cfg.GrammarOps},
	}
	for _, selection := range selections {
		known := operatorNames(selection.category)
		if len(selection.names) > len(known) {
			return fmt.Errorf("too many %s operators", selection.category)
		}
		seen := make(map[string]bool, len(selection.names))
		for _, name := range selection.names {
			if !slices.Contains(known, name) {
				return fmt.Errorf("unknown %s operator", selection.category)
			}
			if seen[name] {
				return fmt.Errorf("duplicate %s operator", selection.category)
			}
			seen[name] = true
			for _, requirement := range operatorPrerequisites[selection.category+":"+name] {
				if !features.permits(requirement) {
					return fmt.Errorf("%s operator %s requires %s", selection.category, name, requirement)
				}
			}
		}
	}
	return nil
}
