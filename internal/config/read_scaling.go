package config

import (
	"fmt"
	"os"
	"time"
)

// Credentials never enter the public configuration response or validation errors.
type ReadScalingConfig struct {
	ReplicaURI       string        `json:"-"`
	DashboardRefresh time.Duration `json:"dashboard_refresh"`
}

func (cfg *Config) loadReadScaling() error {
	cfg.ReadScaling.ReplicaURI = os.Getenv("FFUUZZ_DB_READ_REPLICA_URI")
	if text, exists := os.LookupEnv("FFUUZZ_DB_DASHBOARD_REFRESH"); exists {
		interval, err := time.ParseDuration(text)
		if err != nil || interval != 0 && (interval < 5*time.Second || interval > time.Hour) {
			return fmt.Errorf("FFUUZZ_DB_DASHBOARD_REFRESH must be 0s or a duration from 5s to 1h")
		}
		cfg.ReadScaling.DashboardRefresh = interval
	}
	return nil
}
