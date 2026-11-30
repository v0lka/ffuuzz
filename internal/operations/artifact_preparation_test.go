package operations

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

func newPreparedArtifactCaptureFixture(t *testing.T) *artifactVerificationFixture {
	t.Helper()
	f := newArtifactVerificationFixture(t)
	f.finding.Type = model.FindingServerError
	index := 0
	session := model.RecordingSession{
		SchemaVersion: 1,
		Entries: []model.Exchange{{
			Request: model.RequestData{
				Method: "POST", Path: "/PRIVATE_PATH",
				Headers: map[string][]string{"Authorization": {"PRIVATE_CREDENTIAL"}},
				BodyB64: base64.StdEncoding.EncodeToString([]byte("PRIVATE_BODY")),
			},
		}},
	}
	data, err := json.Marshal(model.ArtifactPayload{
		SchemaVersion: 2, FindingID: f.expected.FindingID, CampaignID: f.expected.CampaignID,
		RunID: f.expected.ArtifactRunID, Target: model.TargetURL{BaseURL: "https://private.example.test"},
		FailureCriterion: model.FailureCriterion{Type: model.FindingServerError, TimeoutMs: 1000, HTTPStatus: 500},
		Session:          session, MutationSeed: 9007199254740993, MatchedExchangeIndex: &index,
		ServerErrorControlSession: &session,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Whitespace is retained as part of the pinned publication, not re-encoded.
	f.setData(t, append(data, []byte(" \n\t")...))
	return f
}

func assertArtifactPreparationFailure(t *testing.T, prepared *PreparedFindingArtifact, err error, code string) {
	t.Helper()
	if prepared != nil || err == nil || PublicError(err).Code != code {
		t.Fatalf("got input=%v error=%v, want no prepared input and %s", prepared, err, code)
	}
	if strings.Contains(err.Error(), "PRIVATE") || strings.Contains(PublicError(err).Message, "PRIVATE") {
		t.Fatal("private storage or payload data escaped failure", err)
	}
}

func TestPrepareFindingArtifactCapturesOneExactReadWithoutChangingSources(t *testing.T) {
	f := newPreparedArtifactCaptureFixture(t)
	beforeFinding, beforeReceipt, beforeExpected := f.finding, f.receipt, f.expected
	prepared, err := f.service(t).PrepareFindingArtifact(context.Background(), f.expected)
	if err != nil || prepared == nil {
		t.Fatal(prepared, err)
	}
	if prepared.data != string(f.data) {
		t.Fatal("prepared input does not contain the exact pinned bytes")
	}
	want := ArtifactVerification{
		FindingID: f.expected.FindingID, ArtifactID: f.expected.ArtifactID,
		CampaignID: f.expected.CampaignID, ArtifactRunID: f.expected.ArtifactRunID,
		SizeBytes: f.expected.SizeBytes, SHA256: f.expected.SHA256, SchemaVersion: 2,
	}
	if got := prepared.Metadata(); got != want {
		t.Fatal("prepared metadata differs from the exact source", got)
	}
	if f.findingReads != 1 || f.receiptReads != 1 {
		t.Fatal("preparation repeated source reads", f.findingReads, f.receiptReads)
	}
	if !reflect.DeepEqual(f.finding, beforeFinding) || !reflect.DeepEqual(f.receipt, beforeReceipt) || f.expected != beforeExpected {
		t.Fatal("preparation changed source metadata")
	}
	onDisk, err := os.ReadFile(filepath.Join(f.dir, f.receipt.FilePath))
	if err != nil || string(onDisk) != string(f.data) {
		t.Fatal("preparation changed source bytes", err)
	}
}

func TestPrepareFindingArtifactRetainsPrivateCaptureAfterSourceChanges(t *testing.T) {
	for _, change := range []string{"replace_file", "delete_file", "receipt", "finding"} {
		t.Run(change, func(t *testing.T) {
			f := newPreparedArtifactCaptureFixture(t)
			service := f.service(t)
			prepared, err := service.PrepareFindingArtifact(context.Background(), f.expected)
			if err != nil || prepared == nil {
				t.Fatal(prepared, err)
			}
			originalData, originalMetadata := prepared.data, prepared.Metadata()
			code := "ARTIFACT_UNAVAILABLE"
			switch change {
			case "replace_file":
				replacement := strings.ReplaceAll(originalData, "PRIVATE_PATH", "CHANGED_PATH")
				if replacement == originalData || len(replacement) != len(originalData) {
					t.Fatal("replacement must alter bytes while preserving length")
				}
				if err := os.WriteFile(filepath.Join(f.dir, f.receipt.FilePath), []byte(replacement), 0600); err != nil {
					t.Fatal(err)
				}
			case "delete_file":
				if err := os.Remove(filepath.Join(f.dir, f.receipt.FilePath)); err != nil {
					t.Fatal(err)
				}
			case "receipt":
				f.receipt.SHA256, code = strings.Repeat("0", 64), "ARTIFACT_MISMATCH"
			case "finding":
				f.finding.RunID, code = "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee", "ARTIFACT_MISMATCH"
			}
			retry, err := service.PrepareFindingArtifact(context.Background(), f.expected)
			assertArtifactPreparationFailure(t, retry, err, code)
			if prepared.data != originalData || prepared.Metadata() != originalMetadata {
				t.Fatal("captured input followed a later source mutation")
			}
		})
	}
}

func TestPreparedFindingArtifactExposesIndependentMetadataAndRedactsFormatting(t *testing.T) {
	f := newPreparedArtifactCaptureFixture(t)
	prepared, err := f.service(t).PrepareFindingArtifact(context.Background(), f.expected)
	if err != nil || prepared == nil {
		t.Fatal(prepared, err)
	}
	original := prepared.Metadata()
	metadata := prepared.Metadata()
	metadata.FindingID, metadata.SizeBytes, metadata.SHA256 = "PRIVATE_EDIT", 1, "PRIVATE_DIGEST"
	if prepared.Metadata() != original {
		t.Fatal("editing a metadata copy changed private prepared input")
	}
	for _, value := range []any{prepared, *prepared} {
		for _, format := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%+d", "%#x", "%T"} {
			formatted := fmt.Sprintf(format, value)
			if format != "%T" && formatted != prepared.String() {
				t.Fatalf("format %q did not use the redacted representation", format)
			}
			for _, private := range []string{"PRIVATE", "private.example.test", "body_b64", "session", "data:", "data=", f.receipt.FilePath, f.dir} {
				if strings.Contains(formatted, private) {
					t.Fatalf("format %q exposed private input", format)
				}
			}
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		want, err := json.Marshal(original)
		if err != nil || string(encoded) != string(want) {
			t.Fatal("JSON must contain exactly public metadata", err)
		}
	}
	// Nil and zero values have no private input and remain safe to inspect.
	var absent *PreparedFindingArtifact
	if data, err := json.Marshal(absent); err != nil || string(data) != "null" {
		t.Fatal("nil prepared input should serialize as null", err)
	}
	if got := fmt.Sprintf("%#v", PreparedFindingArtifact{}); strings.Contains(got, "data:") {
		t.Fatal("zero prepared input exposed private representation")
	}
}

func TestPrepareFindingArtifactPreservesExactSeedAndOriginalFindingType(t *testing.T) {
	f := newPreparedArtifactCaptureFixture(t)
	// A receipt lookup can observe a live store object changing. The type used
	// to validate this capture must belong to the earlier finding observation.
	f.afterReceipt = func() { f.finding.Type = model.FindingTimeout }
	prepared, err := f.service(t).PrepareFindingArtifact(context.Background(), f.expected)
	if err != nil || prepared == nil {
		t.Fatal("preparation followed a mutated finding type", prepared, err)
	}
	if !strings.Contains(prepared.data, `"mutation_seed":"9007199254740993"`) {
		t.Fatal("capture rounded or reformatted the exact seed")
	}
	var payload model.ArtifactPayload
	if err := json.Unmarshal([]byte(prepared.data), &payload); err != nil || payload.MutationSeed != 9007199254740993 {
		t.Fatal("captured seed cannot be decoded exactly", err)
	}
	if f.finding.Type != model.FindingTimeout || f.findingReads != 1 || f.receiptReads != 1 {
		t.Fatal("fixture did not exercise scalar snapshot across receipt lookup")
	}
}

func TestPrepareFindingArtifactKeepsCancellationAndErrorsPrivate(t *testing.T) {
	for _, scenario := range []string{"before_read", "after_finding", "after_receipt", "deadline", "finding_error", "receipt_error", "wrapped_cancel", "wrapped_deadline", "integrity", "invalid_reference", "missing_finding", "missing_receipt"} {
		t.Run(scenario, func(t *testing.T) {
			f := newPreparedArtifactCaptureFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			want := error(context.Canceled)
			code := ""
			switch scenario {
			case "before_read":
				cancel()
			case "after_finding":
				f.afterFinding = cancel
			case "after_receipt":
				f.afterReceipt = cancel
			case "deadline":
				deadlineCtx, deadlineCancel := context.WithDeadline(context.Background(), time.Unix(0, 0))
				defer deadlineCancel()
				ctx, want = deadlineCtx, context.DeadlineExceeded
			case "finding_error":
				f.findingErr, code = errors.New("PRIVATE_SQL finding failure"), "ARTIFACT_VERIFICATION_UNAVAILABLE"
			case "receipt_error":
				f.receiptErr, code = errors.New("PRIVATE_SQL receipt failure"), "ARTIFACT_VERIFICATION_UNAVAILABLE"
			case "wrapped_cancel":
				f.findingErr = errors.Join(errors.New("PRIVATE_SQL cancellation"), context.Canceled)
			case "wrapped_deadline":
				f.receiptErr = errors.Join(errors.New("PRIVATE_SQL deadline"), context.DeadlineExceeded)
				want = context.DeadlineExceeded
			case "integrity":
				if err := os.WriteFile(filepath.Join(f.dir, f.receipt.FilePath), []byte("PRIVATE_INVALID_BYTES"), 0600); err != nil {
					t.Fatal(err)
				}
				code = "ARTIFACT_UNAVAILABLE"
			case "invalid_reference":
				f.expected.SizeBytes, code = 0, "INVALID_ARTIFACT_REFERENCE"
			case "missing_finding":
				f.missingFinding, code = true, "NOT_FOUND"
			case "missing_receipt":
				f.missingReceipt, code = true, "ARTIFACT_UNAVAILABLE"
			}
			prepared, err := f.service(t).PrepareFindingArtifact(ctx, f.expected)
			if code != "" {
				assertArtifactPreparationFailure(t, prepared, err, code)
			} else if prepared != nil || !errors.Is(err, want) {
				t.Fatal("cancellation returned input or lost its identity", prepared, err)
			}
			if err != nil && (strings.Contains(err.Error(), "PRIVATE") || strings.Contains(PublicError(err).Message, "PRIVATE")) {
				t.Fatal("private detail escaped a preparation failure", err)
			}
			if scenario == "before_read" || scenario == "deadline" || scenario == "invalid_reference" {
				if f.findingReads != 0 || f.receiptReads != 0 {
					t.Fatal("invalid or cancelled input reached storage")
				}
			}
			if f.findingReads > 1 || f.receiptReads > 1 {
				t.Fatal("failed preparation retried a source")
			}
		})
	}
}

func TestPrepareFindingArtifactMissingStorageReturnsNoInput(t *testing.T) {
	for _, missing := range []string{"finding", "receipt"} {
		t.Run(missing, func(t *testing.T) {
			f := newPreparedArtifactCaptureFixture(t)
			service := f.service(t)
			if missing == "finding" {
				service.cfg.Findings = nil
			} else {
				service.cfg.Artifacts = nil
			}
			prepared, err := service.PrepareFindingArtifact(context.Background(), f.expected)
			assertArtifactPreparationFailure(t, prepared, err, "UNAVAILABLE")
			if f.findingReads != 0 || f.receiptReads != 0 {
				t.Fatal("preparation partially read absent storage")
			}
		})
	}
}

func TestPrepareFindingArtifactRequiresContentButMetadataVerificationRemainsEnvelopeOnly(t *testing.T) {
	f := newArtifactVerificationFixture(t)
	service := f.service(t)
	observed, err := service.VerifyFindingArtifact(context.Background(), f.expected)
	if err != nil || observed == nil {
		t.Fatal("metadata verification started interpreting private payload", observed, err)
	}
	prepared, err := service.PrepareFindingArtifact(context.Background(), f.expected)
	assertArtifactPreparationFailure(t, prepared, err, "INVALID_ARTIFACT_INPUT")
	if f.findingReads != 2 || f.receiptReads != 2 {
		t.Fatal("independent reads were repeated or shared a stale capture")
	}
}
