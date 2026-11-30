package cli

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
	"ffuuzz/internal/operations"
)

type attemptArtifactJournalFunc func(context.Context, string, string) (*contract.ReproductionAttempt, error)

func (f attemptArtifactJournalFunc) GetReproductionAttempt(ctx context.Context, task, attempt string) (*contract.ReproductionAttempt, error) {
	return f(ctx, task, attempt)
}

type attemptArtifactReaderFunc func(context.Context, operations.ArtifactVerificationRequest) (*operations.ArtifactVerification, error)

func (f attemptArtifactReaderFunc) VerifyFindingArtifact(ctx context.Context, expected operations.ArtifactVerificationRequest) (*operations.ArtifactVerification, error) {
	return f(ctx, expected)
}

func attemptArtifactFixture() (string, string, *contract.ReproductionAttempt, operations.ArtifactVerificationRequest) {
	const (
		task       = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa1"
		attempt    = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa2"
		finding    = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa3"
		artifact   = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa4"
		campaign   = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa5"
		historical = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa6"
		occurrence = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaa7"
	)
	digest := strings.Repeat("ab", 32)
	record := &contract.ReproductionAttempt{
		ID: attempt, Owner: contract.AttemptOwner{TaskID: task},
		Source: contract.AttemptSource{
			FindingID: finding, ArtifactID: artifact, CampaignID: campaign,
			ArtifactRunID: historical, OccurrenceRunID: occurrence,
			ArtifactSizeBytes: 1234, ArtifactSHA256: digest,
		},
		State: contract.AttemptCancelled, CancelRequested: true,
	}
	expected := operations.ArtifactVerificationRequest{
		FindingID: finding, ArtifactID: artifact, CampaignID: campaign,
		ArtifactRunID: historical, SizeBytes: 1234, SHA256: digest,
	}
	return task, attempt, record, expected
}

func attemptArtifactResult(expected operations.ArtifactVerificationRequest) *operations.ArtifactVerification {
	return &operations.ArtifactVerification{
		FindingID: expected.FindingID, ArtifactID: expected.ArtifactID,
		CampaignID: expected.CampaignID, ArtifactRunID: expected.ArtifactRunID,
		SizeBytes: expected.SizeBytes, SHA256: expected.SHA256, SchemaVersion: 2,
	}
}

func TestAttemptArtifactVerifierRequiresBothPorts(t *testing.T) {
	journal := attemptArtifactJournalFunc(func(context.Context, string, string) (*contract.ReproductionAttempt, error) {
		t.Fatal("constructor read journal")
		return nil, nil
	})
	reader := attemptArtifactReaderFunc(func(context.Context, operations.ArtifactVerificationRequest) (*operations.ArtifactVerification, error) {
		t.Fatal("constructor read artifact")
		return nil, nil
	})
	for _, ports := range []struct {
		journal attemptArtifactJournal
		reader  attemptArtifactReader
	}{{nil, nil}, {journal, nil}, {nil, reader}} {
		if verifier, err := newAttemptArtifactVerifier(ports.journal, ports.reader); verifier != nil || err != contract.ErrInvalid {
			t.Fatalf("missing port accepted: %v, %v", verifier, err)
		}
	}
}

func TestAttemptArtifactVerifierUsesExactHistoricalSourceAndCopiesMetadata(t *testing.T) {
	for _, size := range []int64{1, 1234, contract.MaxAttemptArtifactBytes} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			task, attempt, record, expected := attemptArtifactFixture()
			record.Source.ArtifactSizeBytes, expected.SizeBytes = size, size
			before := *record
			journalCalls, artifactCalls := 0, 0
			verified := attemptArtifactResult(expected)
			verifier, err := newAttemptArtifactVerifier(
				attemptArtifactJournalFunc(func(_ context.Context, gotTask, gotAttempt string) (*contract.ReproductionAttempt, error) {
					journalCalls++
					if gotTask != task || gotAttempt != attempt {
						t.Fatalf("journal identity changed: %q, %q", gotTask, gotAttempt)
					}
					return record, nil
				}),
				attemptArtifactReaderFunc(func(_ context.Context, got operations.ArtifactVerificationRequest) (*operations.ArtifactVerification, error) {
					artifactCalls++
					if got != expected || got.ArtifactRunID == record.Source.OccurrenceRunID {
						t.Fatalf("wrong pinned source: %+v, want %+v", got, expected)
					}
					return verified, nil
				}),
			)
			if err != nil {
				t.Fatal(err)
			}
			result, err := verifier.Verify(context.Background(), task, attempt)
			if err != nil || result == nil || *result != *verified || result == verified {
				t.Fatalf("expected independent metadata result: %+v, %v", result, err)
			}
			if journalCalls != 1 || artifactCalls != 1 || record.ID != before.ID || record.Owner != before.Owner || record.Source != before.Source || record.State != before.State || record.CancelRequested != before.CancelRequested {
				t.Fatalf("observation changed history or repeated reads: journal=%d artifact=%d", journalCalls, artifactCalls)
			}
			verified.SHA256 = "changed after return"
			if result.SHA256 != expected.SHA256 {
				t.Fatal("returned metadata aliases reader storage")
			}
		})
	}
}

func TestAttemptArtifactVerifierPinsSourceAcrossArtifactRead(t *testing.T) {
	task, attempt, record, expected := attemptArtifactFixture()
	verifier, err := newAttemptArtifactVerifier(
		attemptArtifactJournalFunc(func(context.Context, string, string) (*contract.ReproductionAttempt, error) { return record, nil }),
		attemptArtifactReaderFunc(func(_ context.Context, got operations.ArtifactVerificationRequest) (*operations.ArtifactVerification, error) {
			record.Source = contract.AttemptSource{ArtifactRunID: record.Source.OccurrenceRunID}
			if got != expected {
				t.Fatalf("source was substituted: %+v", got)
			}
			return attemptArtifactResult(got), nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	result, err := verifier.Verify(context.Background(), task, attempt)
	if err != nil || result == nil || *result != *attemptArtifactResult(expected) {
		t.Fatalf("source mutation affected pinned verification: %+v, %v", result, err)
	}
}

func TestAttemptArtifactVerifierRejectsCallerIDsBeforeReads(t *testing.T) {
	task, attempt, _, _ := attemptArtifactFixture()
	verifier, err := newAttemptArtifactVerifier(
		attemptArtifactJournalFunc(func(context.Context, string, string) (*contract.ReproductionAttempt, error) {
			t.Fatal("invalid caller identity reached journal")
			return nil, nil
		}),
		attemptArtifactReaderFunc(func(context.Context, operations.ArtifactVerificationRequest) (*operations.ArtifactVerification, error) {
			t.Fatal("invalid caller identity reached artifact reader")
			return nil, nil
		}),
	)
	if err != nil {
		t.Fatal(err)
	}
	for _, ids := range [][2]string{
		{"", attempt}, {"invalid", attempt}, {strings.ToUpper(task), attempt},
		{strings.ReplaceAll(task, "-", ""), attempt}, {task, ""}, {task, "invalid"}, {task, strings.ToUpper(attempt)},
	} {
		if result, err := verifier.Verify(context.Background(), ids[0], ids[1]); result != nil || err != contract.ErrInvalid {
			t.Fatalf("noncanonical caller identity accepted: %q, %q: %+v, %v", ids[0], ids[1], result, err)
		}
	}
}

func TestAttemptArtifactVerifierRejectsInvalidJournalSourceBeforeArtifactRead(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*contract.ReproductionAttempt) *contract.ReproductionAttempt
		want   error
	}{
		{"missing attempt", func(*contract.ReproductionAttempt) *contract.ReproductionAttempt { return nil }, contract.ErrPermission},
		{"foreign task", func(r *contract.ReproductionAttempt) *contract.ReproductionAttempt {
			r.Owner.TaskID = r.Source.CampaignID
			return r
		}, contract.ErrPermission},
		{"wrong attempt", func(r *contract.ReproductionAttempt) *contract.ReproductionAttempt {
			r.ID = r.Source.FindingID
			return r
		}, contract.ErrPermission},
		{"legacy size", func(r *contract.ReproductionAttempt) *contract.ReproductionAttempt {
			r.Source.ArtifactSizeBytes = 0
			return r
		}, contract.ErrExecutionInputsUnavailable},
		{"missing historical run", func(r *contract.ReproductionAttempt) *contract.ReproductionAttempt {
			r.Source.ArtifactRunID = ""
			return r
		}, contract.ErrExecutionInputsUnavailable},
		{"negative size", func(r *contract.ReproductionAttempt) *contract.ReproductionAttempt {
			r.Source.ArtifactSizeBytes = -1
			return r
		}, contract.ErrPermission},
		{"oversized", func(r *contract.ReproductionAttempt) *contract.ReproductionAttempt {
			r.Source.ArtifactSizeBytes = contract.MaxAttemptArtifactBytes + 1
			return r
		}, contract.ErrPermission},
		{"invalid finding", func(r *contract.ReproductionAttempt) *contract.ReproductionAttempt {
			r.Source.FindingID = "invalid"
			return r
		}, contract.ErrPermission},
		{"invalid artifact", func(r *contract.ReproductionAttempt) *contract.ReproductionAttempt {
			r.Source.ArtifactID = "invalid"
			return r
		}, contract.ErrPermission},
		{"invalid campaign", func(r *contract.ReproductionAttempt) *contract.ReproductionAttempt {
			r.Source.CampaignID = "invalid"
			return r
		}, contract.ErrPermission},
		{"invalid historical run", func(r *contract.ReproductionAttempt) *contract.ReproductionAttempt {
			r.Source.ArtifactRunID = "invalid"
			return r
		}, contract.ErrPermission},
		{"noncanonical source ID", func(r *contract.ReproductionAttempt) *contract.ReproductionAttempt {
			r.Source.ArtifactID = strings.ToUpper(r.Source.ArtifactID)
			return r
		}, contract.ErrPermission},
		{"missing digest", func(r *contract.ReproductionAttempt) *contract.ReproductionAttempt {
			r.Source.ArtifactSHA256 = ""
			return r
		}, contract.ErrPermission},
		{"short digest", func(r *contract.ReproductionAttempt) *contract.ReproductionAttempt {
			r.Source.ArtifactSHA256 = strings.Repeat("ab", 31)
			return r
		}, contract.ErrPermission},
		{"invalid digest", func(r *contract.ReproductionAttempt) *contract.ReproductionAttempt {
			r.Source.ArtifactSHA256 = strings.Repeat("gh", 32)
			return r
		}, contract.ErrPermission},
		{"uppercase digest", func(r *contract.ReproductionAttempt) *contract.ReproductionAttempt {
			r.Source.ArtifactSHA256 = strings.ToUpper(r.Source.ArtifactSHA256)
			return r
		}, contract.ErrPermission},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			task, attempt, record, _ := attemptArtifactFixture()
			record = tc.mutate(record)
			journalCalls := 0
			verifier, err := newAttemptArtifactVerifier(
				attemptArtifactJournalFunc(func(context.Context, string, string) (*contract.ReproductionAttempt, error) {
					journalCalls++
					return record, nil
				}),
				attemptArtifactReaderFunc(func(context.Context, operations.ArtifactVerificationRequest) (*operations.ArtifactVerification, error) {
					t.Fatal("invalid or legacy source reached artifact reader")
					return nil, nil
				}),
			)
			if err != nil {
				t.Fatal(err)
			}
			if result, err := verifier.Verify(context.Background(), task, attempt); result != nil || err != tc.want || journalCalls != 1 {
				t.Fatalf("invalid source accepted or wrong error: %+v, %v, journal=%d", result, err, journalCalls)
			}
		})
	}
}

func TestAttemptArtifactVerifierSanitizesJournalErrors(t *testing.T) {
	for _, category := range []error{
		contract.ErrNotFound, contract.ErrInvalid, contract.ErrPermission, contract.ErrOwnership,
		contract.ErrClosed, contract.ErrConflict, contract.ErrRoleUnavailable,
		context.Canceled, context.DeadlineExceeded, errors.New("PRIVATE_SQL_FAILURE"),
	} {
		t.Run(category.Error(), func(t *testing.T) {
			task, attempt, _, _ := attemptArtifactFixture()
			verifier, err := newAttemptArtifactVerifier(
				attemptArtifactJournalFunc(func(context.Context, string, string) (*contract.ReproductionAttempt, error) {
					return nil, fmt.Errorf("PRIVATE_STORAGE/path: %w", category)
				}),
				attemptArtifactReaderFunc(func(context.Context, operations.ArtifactVerificationRequest) (*operations.ArtifactVerification, error) {
					t.Fatal("journal error reached artifact reader")
					return nil, nil
				}),
			)
			if err != nil {
				t.Fatal(err)
			}
			want := category
			if strings.Contains(category.Error(), "PRIVATE") {
				want = contract.ErrRoleUnavailable
			}
			if result, err := verifier.Verify(context.Background(), task, attempt); result != nil || err != want {
				t.Fatalf("journal error category/private wrapper escaped: %+v, %v", result, err)
			}
		})
	}
}

func TestAttemptArtifactVerifierRejectsArtifactFailuresAndSubstitution(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*operations.ArtifactVerification) *operations.ArtifactVerification
		err    error
	}{
		{"storage error", nil, errors.New("PRIVATE_PATH/token")},
		{"wrapped cancellation", nil, fmt.Errorf("PRIVATE_PATH: %w", context.Canceled)},
		{"wrapped deadline", nil, fmt.Errorf("PRIVATE_PATH: %w", context.DeadlineExceeded)},
		{"nil result", func(*operations.ArtifactVerification) *operations.ArtifactVerification { return nil }, nil},
		{"finding", func(r *operations.ArtifactVerification) *operations.ArtifactVerification {
			r.FindingID = r.ArtifactID
			return r
		}, nil},
		{"artifact", func(r *operations.ArtifactVerification) *operations.ArtifactVerification {
			r.ArtifactID = r.FindingID
			return r
		}, nil},
		{"campaign", func(r *operations.ArtifactVerification) *operations.ArtifactVerification {
			r.CampaignID = r.FindingID
			return r
		}, nil},
		{"historical run", func(r *operations.ArtifactVerification) *operations.ArtifactVerification {
			r.ArtifactRunID = r.CampaignID
			return r
		}, nil},
		{"size", func(r *operations.ArtifactVerification) *operations.ArtifactVerification { r.SizeBytes++; return r }, nil},
		{"digest", func(r *operations.ArtifactVerification) *operations.ArtifactVerification {
			r.SHA256 = strings.Repeat("cd", 32)
			return r
		}, nil},
		{"schema", func(r *operations.ArtifactVerification) *operations.ArtifactVerification {
			r.SchemaVersion = 1
			return r
		}, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			task, attempt, record, expected := attemptArtifactFixture()
			verified := attemptArtifactResult(expected)
			if tc.mutate != nil {
				verified = tc.mutate(verified)
			}
			calls := 0
			verifier, err := newAttemptArtifactVerifier(
				attemptArtifactJournalFunc(func(context.Context, string, string) (*contract.ReproductionAttempt, error) { return record, nil }),
				attemptArtifactReaderFunc(func(context.Context, operations.ArtifactVerificationRequest) (*operations.ArtifactVerification, error) {
					calls++
					return verified, tc.err
				}),
			)
			if err != nil {
				t.Fatal(err)
			}
			want := contract.ErrExecutionInputsUnavailable
			for _, cancelled := range []error{context.Canceled, context.DeadlineExceeded} {
				if errors.Is(tc.err, cancelled) {
					want = cancelled
				}
			}
			if result, err := verifier.Verify(context.Background(), task, attempt); result != nil || err != want || calls != 1 {
				t.Fatalf("artifact failure/substitution accepted: %+v, %v, calls=%d", result, err, calls)
			}
		})
	}
}

func TestAttemptArtifactVerifierObservesCancellationAtEachReadBoundary(t *testing.T) {
	for _, boundary := range []string{"before", "expired before", "journal", "artifact"} {
		t.Run(boundary, func(t *testing.T) {
			task, attempt, record, expected := attemptArtifactFixture()
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			want := context.Canceled
			switch boundary {
			case "expired before":
				cancel()
				var release context.CancelFunc
				ctx, release = context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
				defer release()
				want = context.DeadlineExceeded
			case "before":
				cancel()
			}
			journalCalls, artifactCalls := 0, 0
			verifier, err := newAttemptArtifactVerifier(
				attemptArtifactJournalFunc(func(got context.Context, _, _ string) (*contract.ReproductionAttempt, error) {
					journalCalls++
					if got != ctx {
						t.Fatal("journal received another context")
					}
					if boundary == "journal" {
						cancel()
					}
					return record, nil
				}),
				attemptArtifactReaderFunc(func(got context.Context, _ operations.ArtifactVerificationRequest) (*operations.ArtifactVerification, error) {
					artifactCalls++
					if got != ctx {
						t.Fatal("artifact reader received another context")
					}
					if boundary == "artifact" {
						cancel()
					}
					return attemptArtifactResult(expected), nil
				}),
			)
			if err != nil {
				t.Fatal(err)
			}
			if result, err := verifier.Verify(ctx, task, attempt); result != nil || err != want {
				t.Fatalf("cancelled observation returned metadata: %+v, %v", result, err)
			}
			wantJournal, wantArtifact := 0, 0
			if boundary == "journal" || boundary == "artifact" {
				wantJournal = 1
			}
			if boundary == "artifact" {
				wantArtifact = 1
			}
			if journalCalls != wantJournal || artifactCalls != wantArtifact {
				t.Fatalf("read continued after cancellation: journal=%d artifact=%d", journalCalls, artifactCalls)
			}
		})
	}
}
