package model

import "errors"

// RuntimeLimits bound the combined load of this engine process. Campaign RPS
// and worker settings are additional, narrower limits.
type RuntimeLimits struct {
	MaxCampaigns int  `json:"max_campaigns"`
	MaxWorkers   int  `json:"max_workers"`
	RPS          int  `json:"rps"`
	AdaptiveRPS  bool `json:"adaptive_rps"`
}

func DefaultRuntimeLimits() RuntimeLimits {
	return RuntimeLimits{MaxCampaigns: 4, MaxWorkers: 32, RPS: 200, AdaptiveRPS: true}
}

func (l RuntimeLimits) Validate() error {
	if l.MaxCampaigns < 1 || l.MaxCampaigns > 64 || l.MaxWorkers < 1 || l.MaxWorkers > 1024 || l.RPS < 1 || l.RPS > 100000 {
		return errors.New("runtime limits require campaigns 1..64, workers 1..1024 and RPS 1..100000")
	}
	return nil
}

var ErrResourceLimit = errors.New("runtime resource limit reached")
