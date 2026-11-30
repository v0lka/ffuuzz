package model

// MaskedSecretValue preserves a configured secret across public editor round trips.
const MaskedSecretValue = "••••••••"

// MutationConfig controls which mutation strategies are enabled and their intensity.
// Operator lists (URI, Header, JSON, Param, Primitive, Sequence) allow fine-grained
// control over individual mutation operators within each category. When nil or empty,
// all operators in that category are enabled.
type MutationConfig struct {
	LLM           LLMMutationConfig `json:"llm,omitempty"`
	XMLBody       bool              `json:"xml_body"`
	MultipartBody bool              `json:"multipart_body"`
	GraphQL       bool              `json:"graphql"`
	Auth          bool              `json:"auth"`
	CORS          bool              `json:"cors"`
	Encoding      bool              `json:"encoding"`
	Grammar       bool              `json:"grammar"`

	DependencyInference      bool                           `json:"dependency_inference"`
	StateMachine             bool                           `json:"state_machine"`
	StateMachineLimits       StateMachineLimits             `json:"state_machine_limits,omitempty"`
	MaxBodyLen               int                            `json:"max_body_len,omitempty"`
	MaxURLLen                int                            `json:"max_url_len,omitempty"`
	MaxHdrLen                int                            `json:"max_header_len,omitempty"`
	MaxSequenceLen           int                            `json:"max_sequence_len,omitempty"`
	GraphQLMaxDepth          int                            `json:"graphql_max_depth,omitempty"`
	GraphQLMaxAliases        int                            `json:"graphql_max_aliases,omitempty"`
	GraphQLMaxBatch          int                            `json:"graphql_max_batch,omitempty"`
	GrammarBNF               string                         `json:"grammar_bnf,omitempty"`
	GrammarStart             string                         `json:"grammar_start,omitempty"`
	XMLXXEURI                string                         `json:"xml_xxe_uri,omitempty"`
	XML                      []string                       `json:"xml_operators,omitempty"`
	Multipart                []string                       `json:"multipart_operators,omitempty"`
	GraphQLOps               []string                       `json:"graphql_operators,omitempty"`
	AuthOps                  []string                       `json:"auth_operators,omitempty"`
	AuthHMACKey              string                         `json:"auth_hmac_key,omitempty"`
	AuthConfusionKey         string                         `json:"auth_confusion_key,omitempty"`
	CORSOps                  []string                       `json:"cors_operators,omitempty"`
	EncodingOps              []string                       `json:"encoding_operators,omitempty"`
	GrammarOps               []string                       `json:"grammar_operators,omitempty"`
	PathQuery                bool                           `json:"path_query"`
	AllowMalformedHeaders    bool                           `json:"allow_malformed_headers,omitempty"`
	AllowMalformedURI        bool                           `json:"allow_malformed_uri,omitempty"`
	Headers                  bool                           `json:"headers"`
	JSONBody                 bool                           `json:"json_body"`
	AllowMalformedJSON       bool                           `json:"allow_malformed_json,omitempty"`
	AllowMalformedMultipart  bool                           `json:"allow_malformed_multipart,omitempty"`
	AllowMalformedEncoding   bool                           `json:"allow_malformed_encoding,omitempty"`
	PrimitiveBody            bool                           `json:"primitive_body,omitempty"`
	SchemaAware              bool                           `json:"schema_aware,omitempty"`
	CombineMutations         bool                           `json:"combine_mutations,omitempty"`
	HeaderDictionary         map[string][]string            `json:"header_dictionary,omitempty"`
	HeaderEndpointDictionary map[string]map[string][]string `json:"header_endpoint_dictionary,omitempty"`
	Params                   bool                           `json:"params"`
	Sequence                 bool                           `json:"sequence"`
	Intensity                float64                        `json:"intensity"`

	// Per-category operator filters. Only listed operators are enabled.
	// Nil/empty means all operators in that category are enabled.
	URI       []string `json:"uri_operators,omitempty"`
	Header    []string `json:"header_operators,omitempty"`
	JSON      []string `json:"json_operators,omitempty"`
	Param     []string `json:"param_operators,omitempty"`
	Primitive []string `json:"primitive_operators,omitempty"`
	Seq       []string `json:"sequence_operators,omitempty"`
}

// MutationChange describes an exact field edit before replay substitutions.
// Body values remain base64 so binary payloads survive JSON serialization.
type MutationChange struct {
	LLM           *LLMMutationProvenance `json:"llm,omitempty"`
	Category      string                 `json:"category"`
	Operator      string                 `json:"operator"`
	Family        string                 `json:"family"`
	Locator       string                 `json:"locator"`
	Target        string                 `json:"target,omitempty"`
	JSONPointer   string                 `json:"json_pointer,omitempty"`
	OldValue      string                 `json:"old_value"`
	NewValue      string                 `json:"new_value"`
	Mode          string                 `json:"mode"`
	ExpectedRules []FindingType          `json:"expected_rules,omitempty"`
}

// MutationTrace refers to the generated candidate, even if triage later reduces
// the artifact session. RequestIDs preserve its original exchange ordering.
type MutationTrace struct {
	Version           int                `json:"version"`
	Stage             string             `json:"stage"`
	RequestIDs        []string           `json:"request_ids"`
	ChangesByExchange [][]MutationChange `json:"changes_by_exchange"`
	SequenceChanges   []MutationChange   `json:"sequence_changes,omitempty"`
}

func CloneMutationChanges(changes []MutationChange) []MutationChange {
	if changes == nil {
		return nil
	}
	out := append([]MutationChange(nil), changes...)
	for i := range out {
		out[i].ExpectedRules = append([]FindingType(nil), out[i].ExpectedRules...)
		if changes[i].LLM != nil {
			provenance := *changes[i].LLM
			out[i].LLM = &provenance
		}
	}
	return out
}
