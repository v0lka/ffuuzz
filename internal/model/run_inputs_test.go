package model

import (
	"testing"
	"time"
)

// Disabled retention cannot silently keep credentials, and explicit lifetimes stay bounded.
func TestRunInputRetentionPolicy(t *testing.T) {
	for _, tc := range []struct {
		cfg     RunInputRetention
		hours   int
		invalid bool
	}{
		{RunInputRetention{}, 0, false}, {RunInputRetention{false, 24}, 0, true},
		{RunInputRetention{true, 0}, 24, false}, {RunInputRetention{true, 1}, 1, false},
		{RunInputRetention{true, 168}, 168, false}, {RunInputRetention{true, -1}, 0, true}, {RunInputRetention{true, 169}, 0, true},
	} {
		got, err := tc.cfg.Duration()
		if (err != nil) != tc.invalid || !tc.invalid && got != time.Duration(tc.hours)*time.Hour {
			t.Fatal(tc, got, err)
		}
	}
}
