package model

// Public capabilities omit connection addresses and authentication settings.
type LLMBackendInfo struct {
	ID       string `json:"id"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
	Enabled  bool   `json:"enabled"`
}
