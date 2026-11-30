package mcp

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

// Exercise the SDK boundary itself, including numbers outside float64's exact range.
func TestSDKIntegerArgumentsPreserveExactInt64(t *testing.T) {
	s, _, _, _ := fixture(t)
	type input struct {
		Seed int64 `json:"seed"`
	}
	var executed atomic.Int32
	add(s, "integer_arguments", "Test exact integer arguments", true, func(_ context.Context, in input) (any, error) {
		executed.Add(1)
		return map[string]string{"seed": strconv.FormatInt(in.Seed, 10)}, nil
	})
	c := client(t, s)
	for _, seed := range []string{"0", "9007199254740993", "-9007199254740993", "9223372036854775807", "-9223372036854775808"} {
		out := output(t, call(t, c, "integer_arguments", json.RawMessage(`{"seed":`+seed+`}`)))
		if out["seed"] != seed {
			t.Fatal("SDK changed an integer argument", seed, out)
		}
	}
	for _, raw := range []string{`{"seed":9223372036854775808}`, `{"seed":-9223372036854775809}`, `{"seed":1.5}`, `{"seed":"PRIVATE_VALUE"}`, `{"seed":1,"unknown":true}`} {
		r := call(t, c, "integer_arguments", json.RawMessage(raw))
		if !r.IsError {
			t.Fatal("invalid integer arguments were accepted", raw)
		}
		// Go decode failures expose only a fixed public message, never the input value.
		encoded, _ := json.Marshal(r)
		if strings.Contains(raw, "9223372036854775808") && strings.Contains(string(encoded), raw) {
			t.Fatal("invalid argument bytes entered the public error")
		}
	}
	if executed.Load() != 5 {
		t.Fatal("invalid arguments reached the application", executed.Load())
	}
}
