package model

// LLMMutationConfig opts a campaign into bounded preparation before replay.
// Connection settings and credentials remain owned by the server.
type LLMMutationConfig struct {
	Enabled     bool `json:"enabled"`
	MaxTargets  int  `json:"max_targets,omitempty"`
	MaxPayloads int  `json:"max_payloads,omitempty"`
	TimeoutSec  int  `json:"timeout_sec,omitempty"`
}

// LLMMutationProvenance identifies the frozen plan used for an exact field edit.
// Reproduction uses the saved candidate bytes, without another model request.
type LLMMutationProvenance struct {
	Version       int    `json:"version"`
	Model         string `json:"model"`
	PromptVersion string `json:"prompt_version"`
	PlanSHA256    string `json:"plan_sha256"`
	TargetID      string `json:"target_id"`
}
