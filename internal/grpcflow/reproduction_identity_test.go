package grpcflow

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

// Every accepted UUID spelling addresses the same in-flight reproduction.
func TestReproductionUUIDAliasesShareOwnership(t *testing.T) {
	s, _, target, in := fixture(t)
	target.block = true
	target.entered = make(chan struct{})
	const id = "abcdefab-cdef-4abc-8def-abcdefabcdef"
	f := model.GRPCFinding{ID: id, CampaignID: "11111111-1111-4111-8111-111111111111", SchemaID: in.Request.SchemaID,
		CreatedAt: time.Now(), Control: in.Request, Candidate: in.Request}
	if err := s.save(context.Background(), "finding", id, f.CampaignID, "CONFIRMED", f.CreatedAt, f); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := s.Reproduce(ctx, id, model.GRPCReplayTLS{}); done <- err }()
	waitLifecycle(t, target.entered)

	// A regression must fail promptly instead of blocking a second target call forever.
	for _, alias := range []string{strings.ToUpper(id), "{" + id + "}", "urn:uuid:" + id, strings.ReplaceAll(id, "-", "")} {
		second, stop := context.WithTimeout(context.Background(), 100*time.Millisecond)
		_, err := s.Reproduce(second, alias, model.GRPCReplayTLS{})
		stop()
		if !errors.Is(err, model.ErrResourceLimit) {
			t.Errorf("alias %q started duplicate work: %v", alias, err)
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) || target.calls.Load() != 1 {
		t.Fatal("unexpected target work", target.calls.Load(), err)
	}
}

// Invalid IDs are rejected before acquiring execution capacity or touching storage.
func TestReproductionRejectsInvalidUUIDBeforeAdmission(t *testing.T) {
	s, _, target, _ := fixture(t)
	if _, err := s.Reproduce(context.Background(), "invalid", model.GRPCReplayTLS{}); !errors.Is(err, model.ErrGRPCInput) {
		t.Fatal(err)
	}
	if len(s.jobs) != 0 || target.calls.Load() != 0 {
		t.Fatal("invalid identity consumed execution resources")
	}
}
