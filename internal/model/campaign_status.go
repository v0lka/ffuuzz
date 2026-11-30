package model

// Terminal identifies completed runs; CREATED remains restartable but unfinished.
func (s CampaignStatus) Terminal() bool {
	return s == CampaignStopped || s == CampaignFinished || s == CampaignFailed
}
func (s CampaignStatus) CanStart() bool { return s == CampaignCreated || s.Terminal() }

// CanEdit permits configuration and seed changes only between runs.
func (s CampaignStatus) CanEdit() bool { return s.CanStart() }
func (s CampaignStatus) CanStop() bool { return s == CampaignStarting || s == CampaignRunning }
func (s CampaignStatus) Active() bool  { return s.CanStop() || s == CampaignStopping }
func (s CampaignStatus) Valid() bool   { return s.CanStart() || s.Active() }

// CanTransitionTo is shared by command validation and engine status writes.
// Stopping an active run also covers recovery after a process restart.
func (s CampaignStatus) CanTransitionTo(target CampaignStatus) bool {
	switch target {
	case CampaignStarting:
		return s.CanStart()
	case CampaignRunning:
		return s == CampaignStarting
	case CampaignStopping:
		return s.CanStop()
	case CampaignStopped, CampaignFailed:
		return s.Active()
	case CampaignFinished:
		return s == CampaignRunning || s == CampaignStopping
	default:
		return false
	}
}
