package model

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// Legacy input is resolved once; explicit zero survives edits and persistence.
func TestSequenceSharePresenceRoundTrips(t *testing.T) {
	for _, tc := range []struct {
		limits  string
		enabled bool
		want    float64
	}{
		{`{"workers":2}`, true, 1},
		{`{"workers":2}`, false, 0},
		{`{"workers":2,"sequence_share":0}`, true, 0},
		{`{"workers":2,"sequence_share":0.5}`, true, 0.5},
	} {
		t.Run(fmt.Sprintf("%t/%s", tc.enabled, tc.limits), func(t *testing.T) {
			data := []byte(fmt.Sprintf(`{"mutations":{"sequence":%t},"limits":%s}`, tc.enabled, tc.limits))
			for range 3 {
				var cfg CampaignConfig
				if err := json.Unmarshal(data, &cfg); err != nil {
					t.Fatal(err)
				}
				if cfg.Limits.SequenceShare != tc.want || cfg.Limits.Workers != 2 || cfg.Mutations.Sequence != tc.enabled {
					t.Fatal(cfg)
				}
				var err error
				data, err = json.Marshal(cfg)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(string(data), `"sequence_share":`) {
					t.Fatal("resolved configuration lost share", string(data))
				}
			}
		})
	}
	data, err := json.Marshal(CampaignLimits{SequenceShare: 0})
	if err != nil || !strings.Contains(string(data), `"sequence_share":0`) {
		t.Fatal(string(data), err)
	}
}

func TestSequenceShareRejectsNullAndInvalidTypes(t *testing.T) {
	for _, share := range []string{`null`, `"0"`, `{}`} {
		var cfg CampaignConfig
		if err := json.Unmarshal([]byte(`{"limits":{"sequence_share":`+share+`}}`), &cfg); err == nil {
			t.Fatal("ambiguous sequence share accepted", share)
		}
	}
}
