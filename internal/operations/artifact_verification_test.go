package operations

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/model"
)

type artifactVerificationFixture struct {
	dir                        string
	finding                    model.Finding
	receipt                    model.Artifact
	expected                   ArtifactVerificationRequest
	data                       []byte
	findingReads, receiptReads int
	missingFinding             bool
	missingReceipt             bool
	findingErr, receiptErr     error
	afterFinding, afterReceipt func()
}

func newArtifactVerificationFixture(t *testing.T) *artifactVerificationFixture {
	t.Helper()
	f := &artifactVerificationFixture{dir: t.TempDir()}
	f.finding = model.Finding{
		ID: "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", CampaignID: "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
		ArtifactID: "cccccccc-cccc-4ccc-8ccc-cccccccccccc", RunID: "dddddddd-dddd-4ddd-8ddd-dddddddddddd",
		MutationPayload: "PRIVATE_MUTATION", Endpoint: "/PRIVATE_PATH", ReproduceStatus: "CONFIRMED",
	}
	f.receipt = model.Artifact{ID: f.finding.ArtifactID, FindingID: f.finding.ID, State: "READY", FilePath: "PRIVATE_DIRECTORY/evidence.json"}
	f.expected = ArtifactVerificationRequest{FindingID: f.finding.ID, ArtifactID: f.finding.ArtifactID, CampaignID: f.finding.CampaignID, ArtifactRunID: f.finding.RunID}
	f.setData(t, []byte(`{"schema_version":2,"finding_id":"`+f.finding.ID+`","campaign_id":"`+f.finding.CampaignID+`","run_id":"`+f.finding.RunID+`","target":{"base_url":"https://PRIVATE_HOST"},"session":{"entries":[{"request":{"path":"/PRIVATE_PATH","headers":{"Authorization":["PRIVATE_CREDENTIAL"]},"body":"PRIVATE_BODY"}}]}}`))
	return f
}

func (f *artifactVerificationFixture) setData(t *testing.T, data []byte) {
	t.Helper()
	f.data = append([]byte(nil), data...)
	f.expected.SizeBytes = int64(len(data))
	f.expected.SHA256 = artifactio.Digest(data)
	f.receipt.SizeBytes, f.receipt.SHA256 = f.expected.SizeBytes, f.expected.SHA256
	if err := artifactio.Write(context.Background(), f.dir, f.receipt.FilePath, data); err != nil {
		t.Fatal(err)
	}
}

func (f *artifactVerificationFixture) service(t *testing.T) *FindingService {
	t.Helper()
	return &FindingService{cfg: findingDependencies{
		ArtifactDir: f.dir,
		Findings: evidenceSourceFindingStore{get: func(_ context.Context, id string) (*model.Finding, error) {
			f.findingReads++
			if id != f.expected.FindingID {
				t.Fatal("read a different finding")
			}
			if f.afterFinding != nil {
				f.afterFinding()
			}
			if f.findingErr != nil || f.missingFinding {
				return nil, f.findingErr
			}
			return &f.finding, nil
		}},
		Artifacts: reportArtifactStoreFunc(func(_ context.Context, id string) (*model.Artifact, error) {
			f.receiptReads++
			if id != f.expected.FindingID {
				t.Fatal("read a different artifact association")
			}
			if f.afterReceipt != nil {
				f.afterReceipt()
			}
			if f.receiptErr != nil || f.missingReceipt {
				return nil, f.receiptErr
			}
			return &f.receipt, nil
		}),
	}}
}

func assertArtifactVerificationFailure(t *testing.T, result *ArtifactVerification, err error, code string) {
	t.Helper()
	if result != nil || err == nil || PublicError(err).Code != code {
		t.Fatalf("got result=%+v error=%v, want no metadata and %s", result, err, code)
	}
	if strings.Contains(err.Error(), "PRIVATE") || strings.Contains(PublicError(err).Message, "PRIVATE") {
		t.Fatal("private storage or artifact data escaped error", err)
	}
}

func TestVerifyFindingArtifactReturnsOnlyPinnedMetadataWithoutChangingSources(t *testing.T) {
	f := newArtifactVerificationFixture(t)
	beforeFinding, beforeReceipt, beforeExpected := f.finding, f.receipt, f.expected
	result, err := f.service(t).VerifyFindingArtifact(context.Background(), f.expected)
	if err != nil || result == nil {
		t.Fatal(result, err)
	}
	if result.FindingID != f.expected.FindingID || result.ArtifactID != f.expected.ArtifactID || result.CampaignID != f.expected.CampaignID || result.ArtifactRunID != f.expected.ArtifactRunID || result.SizeBytes != f.expected.SizeBytes || result.SHA256 != f.expected.SHA256 || result.SchemaVersion != 2 {
		t.Fatal("verification substituted pinned metadata", result)
	}
	if f.findingReads != 1 || f.receiptReads != 1 {
		t.Fatal("verification repeated source reads", f.findingReads, f.receiptReads)
	}
	encoded, err := json.Marshal(result)
	if err != nil || strings.Contains(string(encoded), "PRIVATE") || strings.Contains(string(encoded), "session") || strings.Contains(string(encoded), "target") {
		t.Fatal("verification contains private or executable input", string(encoded), err)
	}
	if !reflect.DeepEqual(f.finding, beforeFinding) || !reflect.DeepEqual(f.receipt, beforeReceipt) || !reflect.DeepEqual(f.expected, beforeExpected) {
		t.Fatal("verification changed source metadata")
	}
	onDisk, err := os.ReadFile(filepath.Join(f.dir, f.receipt.FilePath))
	if err != nil || string(onDisk) != string(f.data) {
		t.Fatal("verification changed source bytes", err)
	}
}

func TestVerifyFindingArtifactRejectsInvalidPinnedReferencesBeforeReading(t *testing.T) {
	type invalidCase struct {
		name string
		edit func(*ArtifactVerificationRequest)
	}
	cases := []invalidCase{
		{"zero_size", func(r *ArtifactVerificationRequest) { r.SizeBytes = 0 }},
		{"negative_size", func(r *ArtifactVerificationRequest) { r.SizeBytes = -1 }},
		{"oversized", func(r *ArtifactVerificationRequest) { r.SizeBytes = 4<<20 + 1 }},
		{"missing_digest", func(r *ArtifactVerificationRequest) { r.SHA256 = "" }},
		{"short_digest", func(r *ArtifactVerificationRequest) { r.SHA256 = strings.Repeat("a", 63) }},
		{"long_digest", func(r *ArtifactVerificationRequest) { r.SHA256 = strings.Repeat("a", 1024) }},
		{"invalid_digest", func(r *ArtifactVerificationRequest) { r.SHA256 = strings.Repeat("z", 64) }},
		{"uppercase_digest", func(r *ArtifactVerificationRequest) { r.SHA256 = strings.Repeat("A", 64) }},
	}
	for _, field := range []string{"finding", "artifact", "campaign", "run"} {
		for _, value := range []string{"", "PRIVATE_INVALID_ID", "AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA", "aaaaaaaaaaaa4aaa8aaaaaaaaaaaaaaa", "{aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa}"} {
			cases = append(cases, invalidCase{field + "_" + value, func(r *ArtifactVerificationRequest) {
				switch field {
				case "finding":
					r.FindingID = value
				case "artifact":
					r.ArtifactID = value
				case "campaign":
					r.CampaignID = value
				case "run":
					r.ArtifactRunID = value
				}
			}})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newArtifactVerificationFixture(t)
			tc.edit(&f.expected)
			result, err := f.service(t).VerifyFindingArtifact(context.Background(), f.expected)
			assertArtifactVerificationFailure(t, result, err, "INVALID_ARTIFACT_REFERENCE")
			if f.findingReads != 0 || f.receiptReads != 0 {
				t.Fatal("invalid reference reached storage", f.findingReads, f.receiptReads)
			}
		})
	}
}

func TestVerifyFindingArtifactRejectsSourceSubstitution(t *testing.T) {
	for _, field := range []string{"finding_id", "campaign_id", "artifact_id", "historical_run_id", "missing_finding_artifact", "missing_finding_run", "receipt_id", "receipt_finding", "receipt_size", "receipt_digest", "new_valid_receipt"} {
		t.Run(field, func(t *testing.T) {
			f := newArtifactVerificationFixture(t)
			foreign := "eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"
			switch field {
			case "finding_id":
				f.finding.ID = foreign
			case "campaign_id":
				f.finding.CampaignID = foreign
			case "artifact_id":
				f.finding.ArtifactID = foreign
			case "historical_run_id":
				f.finding.RunID = foreign
			case "missing_finding_artifact":
				f.finding.ArtifactID = ""
			case "missing_finding_run":
				f.finding.RunID = ""
			case "receipt_id":
				f.receipt.ID = foreign
			case "receipt_finding":
				f.receipt.FindingID = foreign
			case "receipt_size":
				f.receipt.SizeBytes++
			case "receipt_digest":
				f.receipt.SHA256 = strings.Repeat("0", 64)
			case "new_valid_receipt":
				pinned := f.expected
				f.setData(t, []byte(strings.ReplaceAll(string(f.data), "PRIVATE_BODY", "REPLACED_BODY")))
				f.receipt.ID = foreign
				f.expected = pinned
			}
			result, err := f.service(t).VerifyFindingArtifact(context.Background(), f.expected)
			assertArtifactVerificationFailure(t, result, err, "ARTIFACT_MISMATCH")
			if f.findingReads != 1 || f.receiptReads > 1 {
				t.Fatal("source rejection attempted fallback", f.findingReads, f.receiptReads)
			}
		})
	}
}

func TestVerifyFindingArtifactRejectsUnavailableAndChangedBytes(t *testing.T) {
	for _, scenario := range []string{"missing_finding", "missing_receipt", "pending", "failed", "legacy", "missing_file", "same_length_tamper", "short_file", "long_file", "matching_new_receipt"} {
		t.Run(scenario, func(t *testing.T) {
			f := newArtifactVerificationFixture(t)
			code := "ARTIFACT_UNAVAILABLE"
			switch scenario {
			case "missing_finding":
				f.missingFinding, code = true, "NOT_FOUND"
			case "missing_receipt":
				f.missingReceipt = true
			case "pending":
				f.receipt.State = "PENDING"
			case "failed":
				f.receipt.State = "FAILED"
			case "legacy":
				f.receipt.State = ""
			case "missing_file":
				if err := os.Remove(filepath.Join(f.dir, f.receipt.FilePath)); err != nil {
					t.Fatal(err)
				}
			case "same_length_tamper", "short_file", "long_file", "matching_new_receipt":
				data := []byte(strings.ReplaceAll(string(f.data), "PRIVATE_BODY", "CHANGED_BODY"))
				if len(data) != len(f.data) {
					t.Fatal("test tamper must retain original length")
				}
				switch scenario {
				case "short_file":
					data = data[:len(data)-1]
				case "long_file":
					data = append(data, ' ')
				case "matching_new_receipt":
					f.receipt.SHA256 = artifactio.Digest(data)
					code = "ARTIFACT_MISMATCH"
				}
				if err := os.WriteFile(filepath.Join(f.dir, f.receipt.FilePath), data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			result, err := f.service(t).VerifyFindingArtifact(context.Background(), f.expected)
			assertArtifactVerificationFailure(t, result, err, code)
			if f.findingReads != 1 || f.receiptReads > 1 {
				t.Fatal("unavailable source caused repeated reads", f.findingReads, f.receiptReads)
			}
		})
	}
}

func TestVerifyFindingArtifactRejectsAmbiguousIdentityEnvelope(t *testing.T) {
	type invalidCase struct {
		name string
		data func(*artifactVerificationFixture) []byte
	}
	cases := []invalidCase{
		{"malformed", func(*artifactVerificationFixture) []byte { return []byte(`{"PRIVATE":"`) }},
		{"null", func(*artifactVerificationFixture) []byte { return []byte(`null`) }},
		{"array", func(*artifactVerificationFixture) []byte { return []byte(`[]`) }},
		{"trailing_document", func(f *artifactVerificationFixture) []byte {
			return append(append([]byte(nil), f.data...), []byte(` {"PRIVATE":"extra"}`)...)
		}},
		{"invalid_utf8", func(f *artifactVerificationFixture) []byte {
			return append(append([]byte(nil), f.data[:len(f.data)-1]...), []byte{',', '"', 'x', '"', ':', '"', 0xff, '"', '}'}...)
		}},
		{"old_schema", func(f *artifactVerificationFixture) []byte {
			return []byte(strings.Replace(string(f.data), `"schema_version":2`, `"schema_version":1`, 1))
		}},
		{"future_schema", func(f *artifactVerificationFixture) []byte {
			return []byte(strings.Replace(string(f.data), `"schema_version":2`, `"schema_version":3`, 1))
		}},
		{"null_schema", func(f *artifactVerificationFixture) []byte {
			return []byte(strings.Replace(string(f.data), `"schema_version":2`, `"schema_version":null`, 1))
		}},
		{"string_schema", func(f *artifactVerificationFixture) []byte {
			return []byte(strings.Replace(string(f.data), `"schema_version":2`, `"schema_version":"2"`, 1))
		}},
		{"duplicate_unknown", func(f *artifactVerificationFixture) []byte {
			return append([]byte(`{"extra":1,"extra":2,`), f.data[1:]...)
		}},
		{"duplicate_escaped", func(f *artifactVerificationFixture) []byte {
			return append([]byte(`{"\u0066inding_id":"`+f.expected.FindingID+`",`), f.data[1:]...)
		}},
		{"long_top_level_key", func(f *artifactVerificationFixture) []byte {
			return append([]byte(`{"`+strings.Repeat("k", 129)+`":0,`), f.data[1:]...)
		}},
		{"too_many_top_level_fields", func(f *artifactVerificationFixture) []byte {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(f.data, &fields); err != nil {
				t.Fatal(err)
			}
			for index := range 65 {
				fields[strings.Repeat("k", index+1)] = json.RawMessage(`0`)
			}
			data, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			return data
		}},
	}
	for _, field := range []string{"schema_version", "finding_id", "campaign_id", "run_id"} {
		cases = append(cases, invalidCase{field + "_case_alias", func(f *artifactVerificationFixture) []byte {
			return []byte(strings.Replace(string(f.data), `"`+field+`":`, `"`+strings.ToUpper(field)+`":`, 1))
		}})
		cases = append(cases, invalidCase{field + "_alias_with_canonical", func(f *artifactVerificationFixture) []byte {
			return append([]byte(`{"`+strings.ToUpper(field)+`":null,`), f.data[1:]...)
		}})
		cases = append(cases, invalidCase{field + "_duplicate", func(f *artifactVerificationFixture) []byte {
			var values map[string]json.RawMessage
			if err := json.Unmarshal(f.data, &values); err != nil {
				t.Fatal(err)
			}
			return append([]byte(`{"`+field+`":`+string(values[field])+`,`), f.data[1:]...)
		}})
		cases = append(cases, invalidCase{field + "_missing", func(f *artifactVerificationFixture) []byte {
			var values map[string]json.RawMessage
			if err := json.Unmarshal(f.data, &values); err != nil {
				t.Fatal(err)
			}
			delete(values, field)
			data, err := json.Marshal(values)
			if err != nil {
				t.Fatal(err)
			}
			return data
		}})
	}
	for _, field := range []string{"finding_id", "campaign_id", "run_id"} {
		for _, value := range []string{`null`, `""`, `"PRIVATE_INVALID_ID"`, `"eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"`, `"AAAAAAAA-AAAA-4AAA-8AAA-AAAAAAAAAAAA"`} {
			cases = append(cases, invalidCase{field + "_" + value, func(f *artifactVerificationFixture) []byte {
				var values map[string]json.RawMessage
				if err := json.Unmarshal(f.data, &values); err != nil {
					t.Fatal(err)
				}
				values[field] = json.RawMessage(value)
				data, err := json.Marshal(values)
				if err != nil {
					t.Fatal(err)
				}
				return data
			}})
		}
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newArtifactVerificationFixture(t)
			f.setData(t, tc.data(f))
			result, err := f.service(t).VerifyFindingArtifact(context.Background(), f.expected)
			assertArtifactVerificationFailure(t, result, err, "INVALID_ARTIFACT")
			if f.findingReads != 1 || f.receiptReads != 1 {
				t.Fatal("invalid JSON caused repeated source reads", f.findingReads, f.receiptReads)
			}
		})
	}
}

func TestVerifyFindingArtifactConfinesFilesystemReads(t *testing.T) {
	for _, scenario := range []string{"traversal", "absolute", "symlink_escape", "directory", "missing_root"} {
		t.Run(scenario, func(t *testing.T) {
			f := newArtifactVerificationFixture(t)
			outside := t.TempDir()
			path := filepath.Join(outside, "PRIVATE_EXTERNAL.json")
			if err := os.WriteFile(path, f.data, 0600); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "traversal":
				f.receipt.FilePath = "../PRIVATE_EXTERNAL.json"
			case "absolute":
				f.receipt.FilePath = path
			case "symlink_escape":
				if err := os.Symlink(path, filepath.Join(f.dir, "escape.json")); err != nil {
					t.Skip(err)
				}
				f.receipt.FilePath = "escape.json"
			case "directory":
				f.receipt.FilePath = "PRIVATE_DIRECTORY"
			case "missing_root":
				f.dir = filepath.Join(f.dir, "PRIVATE_MISSING_ROOT")
			}
			result, err := f.service(t).VerifyFindingArtifact(context.Background(), f.expected)
			assertArtifactVerificationFailure(t, result, err, "ARTIFACT_UNAVAILABLE")
			onDisk, err := os.ReadFile(path)
			if err != nil || string(onDisk) != string(f.data) {
				t.Fatal("external file changed", err)
			}
		})
	}
}

func TestVerifyFindingArtifactKeepsHistoricalIdentityAndAllowsUninterpretedContent(t *testing.T) {
	f := newArtifactVerificationFixture(t)
	data := []byte(`{"schema_version":2,"finding_id":"` + f.expected.FindingID + `","campaign_id":"` + f.expected.CampaignID + `","run_id":"` + f.expected.ArtifactRunID + `","target":null,"session":"PRIVATE_UNINTERPRETED_VALUE","unknown":{"run_id":"eeeeeeee-eeee-4eee-8eee-eeeeeeeeeeee"}}`)
	f.setData(t, append(data, []byte(" \n\t")...))
	result, err := f.service(t).VerifyFindingArtifact(context.Background(), f.expected)
	if err != nil || result == nil || result.ArtifactRunID != f.finding.RunID {
		t.Fatal("metadata verification interpreted execution content or changed historical run", result, err)
	}
}

func TestVerifyFindingArtifactAcceptsExactReadBound(t *testing.T) {
	f := newArtifactVerificationFixture(t)
	f.setData(t, append(append([]byte(nil), f.data...), []byte(strings.Repeat(" ", (4<<20)-len(f.data)))...))
	result, err := f.service(t).VerifyFindingArtifact(context.Background(), f.expected)
	if err != nil || result == nil || result.SizeBytes != 4<<20 {
		t.Fatal("exact read limit was rejected", result, err)
	}
}

func TestVerifyFindingArtifactPreservesCancellationAndHidesStorageFailures(t *testing.T) {
	for _, stage := range []string{"before_read", "after_finding", "after_receipt", "deadline", "finding_error", "receipt_error", "finding_cancel_error", "receipt_deadline_error"} {
		t.Run(stage, func(t *testing.T) {
			f := newArtifactVerificationFixture(t)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			want := error(context.Canceled)
			switch stage {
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
				f.findingErr = errors.New("PRIVATE_SQL finding lookup failed")
			case "receipt_error":
				f.receiptErr = errors.New("PRIVATE_SQL artifact lookup failed")
			case "finding_cancel_error":
				f.findingErr = errors.Join(errors.New("PRIVATE_SQL wrapped cancellation"), context.Canceled)
			case "receipt_deadline_error":
				f.receiptErr = errors.Join(errors.New("PRIVATE_SQL wrapped deadline"), context.DeadlineExceeded)
				want = context.DeadlineExceeded
			}
			result, err := f.service(t).VerifyFindingArtifact(ctx, f.expected)
			if stage == "finding_error" || stage == "receipt_error" {
				assertArtifactVerificationFailure(t, result, err, "ARTIFACT_VERIFICATION_UNAVAILABLE")
			} else if result != nil || !errors.Is(err, want) {
				t.Fatal("cancellation was lost", result, err)
			}
			if stage == "before_read" || stage == "deadline" {
				if f.findingReads != 0 || f.receiptReads != 0 {
					t.Fatal("cancelled request reached storage", f.findingReads, f.receiptReads)
				}
			}
			if f.findingReads > 1 || f.receiptReads > 1 {
				t.Fatal("failed verification retried source reads", f.findingReads, f.receiptReads)
			}
		})
	}
}
