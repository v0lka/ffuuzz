package contract

// FuzzerStep is retained host state. Draft contains canonical private campaign
// configuration bytes and is never included in model-facing projections.
type FuzzerStep struct {
	StepID             string   `json:"step_id"`
	Draft              []byte   `json:"draft"`
	DraftSHA256        string   `json:"draft_sha256"`
	RequestSHA256      string   `json:"request_sha256"`
	OperationRefs      []string `json:"operation_refs"`
	CredentialRefs     []string `json:"credential_refs"`
	CreateOperationID  string   `json:"create_operation_id,omitempty"`
	CampaignID         string   `json:"campaign_id,omitempty"`
	StartOperationID   string   `json:"start_operation_id,omitempty"`
	RunID              string   `json:"run_id,omitempty"`
	ObservationPending bool     `json:"observation_pending"`
	ObservedStarted    bool     `json:"observed_started"`
	RunStatus          string   `json:"run_status,omitempty"`
}
