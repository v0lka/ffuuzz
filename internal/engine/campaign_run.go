package engine

import (
	"encoding/json"
	"math/rand"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

// A run owns nested input maps and a stable scheduling seed before asynchronous preparation.
func prepareCampaignRun(campaign *model.Campaign) (*model.Campaign, *model.CampaignRun, error) {
	data, err := json.Marshal(campaign.Config)
	if err != nil {
		return nil, nil, err
	}
	var config model.CampaignConfig
	if err = json.Unmarshal(data, &config); err != nil {
		return nil, nil, err
	}
	// Persist the same resolved defaults used for optimistic storage comparison.
	config = model.ResolveCampaignRunConfig(config)
	copy := *campaign
	copy.Config = config
	copy.RecordingIDs = append([]string(nil), campaign.RecordingIDs...)
	run := &model.CampaignRun{
		ID: uuid.NewString(), CampaignID: copy.ID, Status: model.CampaignStarting,
		CreatedAt: time.Now().UTC(), Seed: rand.Int63(),
		ConfigVersion: model.CampaignRunConfigVersion, AlgorithmVersion: model.CampaignRunAlgorithmVersion,
		RecordingIDs: append([]string(nil), copy.RecordingIDs...), Config: config,
	}
	return &copy, run, nil
}
