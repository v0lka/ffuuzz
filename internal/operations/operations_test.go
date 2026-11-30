package operations

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

func TestAcceptedJobSurvivesRequestCancellationAndDoesNotRepeat(t *testing.T) {
	ledger := NewMemoryLedger()
	s := NewEphemeral(Config{Ledger: ledger})
	defer func() { _ = s.Close(context.Background()) }()
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	finish := make(chan struct{})
	var runs atomic.Int32
	o, err := s.Submit(ctx, "key", "test", map[string]int{"value": 1}, func(job context.Context) (string, error) {
		runs.Add(1)
		close(started)
		select {
		case <-finish:
			return "resource", nil
		case <-job.Done():
			return "", job.Err()
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	<-started
	cancel()
	repeat, err := s.Submit(context.Background(), "key", "test", map[string]int{"value": 1}, func(context.Context) (string, error) { t.Error("duplicate executed"); return "", nil })
	if err != nil || repeat.ID != o.ID {
		t.Fatalf("repeat: %v %v", repeat, err)
	}
	if _, err := s.Submit(context.Background(), "key", "test", map[string]int{"value": 2}, func(context.Context) (string, error) { return "", nil }); PublicError(err).Code != "IDEMPOTENCY_CONFLICT" {
		t.Fatalf("conflict: %v", err)
	}
	close(finish)
	deadline := time.Now().Add(time.Second)
	for {
		v, err := s.Operation(context.Background(), o.ID)
		if err != nil {
			t.Fatal(err)
		}
		if v.Status == "COMPLETED" {
			if v.ResourceID != "resource" {
				t.Fatal(v)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("job did not complete")
		}
		time.Sleep(time.Millisecond)
	}
	// A new service with the same ledger must return the receipt, never replay it.
	s2 := NewEphemeral(Config{Ledger: ledger})
	defer func() { _ = s2.Close(context.Background()) }()
	v, err := s2.Submit(context.Background(), "key", "test", map[string]int{"value": 1}, func(context.Context) (string, error) { runs.Add(1); return "", nil })
	if err != nil || v.ID != o.ID || runs.Load() != 1 {
		t.Fatalf("restart repeated job: %v %v", v, err)
	}
}
func TestArtifactRootRejectsEscapeAndCanceledRead(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.json")
	if err := os.WriteFile(secret, []byte(`{"finding_id":"secret"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(root, "escape.json")); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"../secret.json", secret, "escape.json"} {
		if _, err := readFixtureArtifact(context.Background(), root, name); err == nil {
			t.Fatalf("read escape %q", name)
		}
	}
	if err := os.WriteFile(filepath.Join(root, "valid.json"), []byte(`{"finding_id":"test"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if p, err := readFixtureArtifact(context.Background(), root, "valid.json"); err != nil || p.FindingID != "test" {
		t.Fatal(p, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := readFixtureArtifact(ctx, root, "valid.json"); err != context.Canceled {
		t.Fatal(err)
	}
}
func TestRedactionKeepsIntegersAndHidesTrafficSecrets(t *testing.T) {
	value := map[string]any{"n": json.Number("9007199254740993"), "body_b64": "secret-body", "mutation_payload": "secret-payload", "query": "q=secret-query", "base_url": "https://name:password@example.com/p?token=secret#x", "headers": map[string][]string{"Authorization": {"secret-header"}, "X-Custom": {"custom-secret"}, "Content-Type": {"application/json"}}, "original_value": "schema-secret"}
	b, err := SanitizeJSON(value)
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	for _, private := range []string{"secret-body", "secret-payload", "secret-query", "password", "secret-header", "custom-secret", "schema-secret"} {
		if strings.Contains(s, private) {
			t.Fatalf("leaked %q: %s", private, s)
		}
	}
	if !strings.Contains(s, "9007199254740993") || !strings.Contains(s, "application/json") {
		t.Fatal(s)
	}
}
func TestFilterRejectsUnboundedOrInvalidArguments(t *testing.T) {
	for _, f := range []FindingFilter{{Limit: 51}, {Offset: -1}, {Type: "invented"}, {Status: "secret"}, {Since: "yesterday"}, {CampaignID: "not-id"}} {
		if _, _, err := NormalizeFilter(f); err == nil {
			t.Fatalf("accepted %+v", f)
		}
	}
}
func TestPrepareImportRejectsDuplicatesAndReferences(t *testing.T) {
	_, _, err := PrepareImportContext(context.Background(), ImportInput{Format: "json", Data: `{"sessions":[{"id":"aa900000-0000-4000-8000-000000000001"},{"id":"aa900000-0000-4000-8000-000000000001"}]}`})
	if PublicError(err).Code != "DUPLICATE_ID" {
		t.Fatal(err)
	}
	_, _, err = PrepareImportContext(context.Background(), ImportInput{Format: "openapi", Data: "openapi: 3.0.3\ninfo: {title: t, version: v}\npaths:\n  /x:\n    $ref: file:///etc/passwd\n"})
	if err == nil {
		t.Fatal("external reference accepted")
	}
	if _, err := SanitizeFinding(model.Finding{MutationPayload: "secret"}); err != nil {
		t.Fatal(err)
	}
}

func TestDeepRedactionAndNonRegularArtifact(t *testing.T) {
	var nested any = map[string]any{"password": "DEEP_PRIVATE"}
	for i := 0; i < 70; i++ {
		nested = map[string]any{"child": nested}
	}
	b, err := SanitizeJSON(nested)
	if err != nil || strings.Contains(string(b), "DEEP_PRIVATE") {
		t.Fatal("depth limit leaked data", err)
	}
	root := t.TempDir()
	if err := syscall.Mkfifo(filepath.Join(root, "pipe"), 0600); err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := ReadPublishedArtifactData(context.Background(), root, model.Artifact{FilePath: "pipe"})
		result <- err
	}()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("FIFO accepted")
		}
	case <-time.After(time.Second):
		t.Fatal("FIFO read blocked")
	}
}

type transientLedger struct {
	*MemoryLedger
	failed atomic.Bool
}

func (l *transientLedger) Update(ctx context.Context, o Operation) error {
	if o.Status == "COMPLETED" && l.failed.CompareAndSwap(false, true) {
		return errors.New("temporary database failure")
	}
	return l.MemoryLedger.Update(ctx, o)
}
func TestReceiptPersistenceRetriesWithoutRepeatingEffectAndRecoversPanic(t *testing.T) {
	l := &transientLedger{MemoryLedger: NewMemoryLedger()}
	s := NewEphemeral(Config{Ledger: l})
	defer func() { _ = s.Close(context.Background()) }()
	var effects atomic.Int32
	o, err := s.Submit(context.Background(), "persist", "test", nil, func(context.Context) (string, error) { effects.Add(1); return "id", nil })
	if err != nil {
		t.Fatal(err)
	}
	await := func(id, status string) *Operation {
		t.Helper()
		until := time.Now().Add(time.Second)
		for {
			o, err := s.Operation(context.Background(), id)
			if err != nil {
				t.Fatal(err)
			}
			if o.Status == status {
				return o
			}
			if time.Now().After(until) {
				t.Fatal("receipt stuck", o)
			}
			time.Sleep(time.Millisecond)
		}
	}
	await(o.ID, "COMPLETED")
	if effects.Load() != 1 || !l.failed.Load() {
		t.Fatal("effect replayed or failure not exercised")
	}
	panicked, err := s.Submit(context.Background(), "panic", "test", nil, func(context.Context) (string, error) { panic("private panic details") })
	if err != nil {
		t.Fatal(err)
	}
	if p := await(panicked.ID, "FAILED"); p.ErrorCode != "INTERNAL_ERROR" {
		t.Fatal(p)
	}
}

// Security tests exercise the publication-aware reader used by actual handlers.
func readFixtureArtifact(ctx context.Context, dir, relative string) (*model.ArtifactPayload, error) {
	data, err := ReadPublishedArtifactData(ctx, dir, model.Artifact{FilePath: relative})
	if err != nil {
		return nil, err
	}
	return parseArtifactPayload(data)
}
