package recorder

import (
	"bytes"
	"context"
	"errors"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
	"net/url"
	"strings"
	"testing"
)

func TestURLSecretsAbsentFromRecorderLogs(t *testing.T) {
	for _, tc := range []struct {
		name      string
		raw       string
		wantError bool
	}{
		{"invalid_escape", "http://log-user-sentinel:log-password-sentinel@example.test/%zz?token=log-query-sentinel#log-fragment-sentinel", true},
		{"port_overflow", "http://log-user-sentinel:log-password-sentinel@example.test:18446744073709551617/resource?token=log-query-sentinel#log-fragment-sentinel", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs bytes.Buffer
			var captured *model.RecordingSession
			store := &mockRecordingInserter{findOrAppendFn: func(_ context.Context, session model.RecordingSession) (string, bool, error) {
				captured = &session
				return "session", false, nil
			}}
			rec := NewDBRecorder(store, nil, zerolog.New(&logs))
			tx := &TxRecord{RequestID: "request", URL: tc.raw, Method: "GET"}
			err := rec.Record(tx)
			if (err != nil) != tc.wantError {
				t.Fatalf("unexpected Record error: %v", err)
			}
			if tc.wantError {
				var parseErr, reference *url.Error
				_, expected := url.Parse(tc.raw)
				if !errors.As(err, &parseErr) || !errors.As(expected, &reference) ||
					parseErr.Op != reference.Op || parseErr.URL != reference.URL ||
					parseErr.Err.Error() != reference.Err.Error() {
					t.Fatal("caller parse error changed")
				}
			} else if captured == nil || captured.Entries[0].Request.Query != "token=log-query-sentinel" {
				t.Fatal("recorded query changed")
			}
			if logs.Len() == 0 {
				t.Fatal("expected recording warning")
			}
			for _, secret := range []string{"log-user-sentinel", "log-password-sentinel", "log-query-sentinel", "log-fragment-sentinel"} {
				if strings.Contains(logs.String(), secret) {
					t.Error("URL secret appears in recorder log")
				}
			}
			if tx.URL != tc.raw {
				t.Fatal("recorded URL changed")
			}
		})
	}
}
