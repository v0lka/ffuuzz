package model

import (
	"encoding/json"
	"errors"
)

// Resolve legacy absence at the wire boundary so API views and execution agree.
func (c *CampaignConfig) UnmarshalJSON(data []byte) error {
	type plain CampaignConfig
	var decoded plain
	wire := struct {
		*plain
		Limits json.RawMessage `json:"limits"`
	}{plain: &decoded}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}

	// Inspect presence without confusing explicit zero with an old missing field.
	type limitsPlain CampaignLimits
	limits := struct {
		*limitsPlain
		SequenceShare json.RawMessage `json:"sequence_share"`
	}{limitsPlain: (*limitsPlain)(&decoded.Limits)}
	if len(wire.Limits) > 0 {
		if err := json.Unmarshal(wire.Limits, &limits); err != nil {
			return err
		}
	}
	if len(limits.SequenceShare) > 0 {
		if string(limits.SequenceShare) == "null" {
			return errors.New("sequence_share must be a number")
		}
		if err := json.Unmarshal(limits.SequenceShare, &decoded.Limits.SequenceShare); err != nil {
			return err
		}
	} else if decoded.Mutations.Sequence {
		decoded.Limits.SequenceShare = 1
	}
	*c = CampaignConfig(decoded)
	return nil
}

// Always persist the resolved share, including zero, before another restart or edit.
func (l CampaignLimits) MarshalJSON() ([]byte, error) {
	type plain CampaignLimits
	return json.Marshal(struct {
		plain
		SequenceShare float64 `json:"sequence_share"`
	}{plain: plain(l), SequenceShare: l.SequenceShare})
}
