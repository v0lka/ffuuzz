package config

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

// PoolConfig bounds data and control connections together. Runtime reserves up
// to two control slots; its retained ownership session uses one additional slot.
type PoolConfig struct {
	MaxOpenConns    int           `json:"max_open_conns"`
	MaxIdleConns    int           `json:"max_idle_conns"`
	ConnMaxLifetime time.Duration `json:"conn_max_lifetime"`
	ConnMaxIdleTime time.Duration `json:"conn_max_idle_time"`
}

func DefaultPoolConfig() PoolConfig { return PoolConfig{32, 8, 5 * time.Minute, time.Minute} }

func (p PoolConfig) Validate() error {
	if p.MaxOpenConns < 2 || p.MaxOpenConns > 1024 || p.MaxIdleConns < 0 || p.MaxIdleConns > p.MaxOpenConns || p.ConnMaxLifetime < 0 || p.ConnMaxIdleTime < 0 {
		return fmt.Errorf("invalid database pool: open connections 2..1024, idle 0..open and nonnegative lifetimes required")
	}
	return nil
}

func (cfg *Config) loadPerformance() error {
	if err := cfg.loadReadScaling(); err != nil {
		return err
	}
	// Keep batching independent from asynchronous filesystem publication.
	if value, exists := os.LookupEnv("FFUUZZ_BATCH_FINDINGS"); exists {
		enabled, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("invalid FFUUZZ_BATCH_FINDINGS: boolean required")
		}
		cfg.BatchFindings = enabled
	}
	if value, exists := os.LookupEnv("FFUUZZ_ASYNC_ARTIFACTS"); exists {
		enabled, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("invalid FFUUZZ_ASYNC_ARTIFACTS: boolean required")
		}
		cfg.ArtifactPipeline.Enabled = enabled
	}
	if value, exists := os.LookupEnv("FFUUZZ_ARTIFACT_QUEUE_FILES"); exists {
		n, err := strconv.Atoi(value)
		if err != nil {
			return fmt.Errorf("invalid FFUUZZ_ARTIFACT_QUEUE_FILES")
		}
		cfg.ArtifactPipeline.Files = n
	}
	if value, exists := os.LookupEnv("FFUUZZ_ARTIFACT_QUEUE_BYTES"); exists {
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return fmt.Errorf("invalid FFUUZZ_ARTIFACT_QUEUE_BYTES")
		}
		cfg.ArtifactPipeline.Bytes = n
	}
	if err := cfg.ArtifactPipeline.Validate(); err != nil {
		return err
	}
	if value, exists := os.LookupEnv("FFUUZZ_ADAPTIVE_RPS"); exists {
		enabled, err := strconv.ParseBool(value)
		if err != nil {
			return fmt.Errorf("invalid FFUUZZ_ADAPTIVE_RPS: boolean required")
		}
		cfg.Runtime.AdaptiveRPS = enabled
	}
	ints := []struct {
		name string
		dest *int
	}{
		{"FFUUZZ_MAX_CAMPAIGNS", &cfg.Runtime.MaxCampaigns},
		{"FFUUZZ_DB_MAX_OPEN_CONNS", &cfg.DatabasePool.MaxOpenConns}, {"FFUUZZ_DB_MAX_IDLE_CONNS", &cfg.DatabasePool.MaxIdleConns},
	}
	for _, setting := range ints {
		if value, exists := os.LookupEnv(setting.name); exists {
			n, err := strconv.Atoi(value)
			if err != nil {
				return fmt.Errorf("invalid %s: integer required", setting.name)
			}
			*setting.dest = n
		}
	}
	for _, setting := range []struct {
		name string
		dest *time.Duration
	}{
		{"FFUUZZ_DB_CONN_MAX_LIFETIME", &cfg.DatabasePool.ConnMaxLifetime}, {"FFUUZZ_DB_CONN_MAX_IDLE_TIME", &cfg.DatabasePool.ConnMaxIdleTime},
	} {
		if value, exists := os.LookupEnv(setting.name); exists {
			d, err := time.ParseDuration(value)
			if err != nil {
				return fmt.Errorf("invalid %s: duration required", setting.name)
			}
			*setting.dest = d
		}
	}
	if err := cfg.Runtime.Validate(); err != nil {
		return err
	}
	if err := cfg.DatabasePool.Validate(); err != nil {
		return err
	}
	return cfg.loadStorage()
}
