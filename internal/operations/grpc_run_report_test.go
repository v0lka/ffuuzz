package operations

import (
	"context"
	"encoding/json"
	"math"
	"strings"
	"testing"

	"ffuuzz/internal/findingreport"
	"ffuuzz/internal/model"
)

func nativeReportManifest(id, algorithm string) *model.GRPCRunManifest {
	return &model.GRPCRunManifest{
		ID: id, ConfigVersion: model.GRPCRunConfigVersion, AlgorithmVersion: algorithm,
		Seed: math.MaxInt64, SchemaDigest: strings.Repeat("a", 64), Operators: []string{"field_removal"},
		MaxTests: 1, MaxRPCs: 12, DurationSec: 300, RPS: 10, ConfirmRuns: 3, RequestMessages: 1, RequestBytes: 6,
	}
}

// Alternate stores cannot turn new manifest fields into an export side channel.
func TestNativeReportValidatesRunProvenance(t *testing.T) {
	source := nativeReportSnapshot()
	source.Campaign.CompletionReason = model.RunTestLimit
	source.Campaign.Run = nativeReportManifest(source.Campaign.ID, model.GRPCRunAlgorithmVersion)
	safe, err := safeGRPCReportSnapshot(context.Background(), source, source.Campaign.ID)
	if err != nil || safe.Campaign.Run == nil || safe.Campaign.Run.Seed != math.MaxInt64 || safe.Campaign.CompletionReason != model.RunTestLimit {
		t.Fatal("native run metadata lost", err)
	}
	safe.Campaign.Run.Operators[0] = "changed"
	if source.Campaign.Run.Operators[0] != "field_removal" {
		t.Fatal("export mutated the stored manifest")
	}
	for _, change := range []func(*model.GRPCRunManifest){
		func(m *model.GRPCRunManifest) { m.ID = "PRIVATE_ID" },
		func(m *model.GRPCRunManifest) { m.AlgorithmVersion = "PRIVATE_ALGORITHM" },
		func(m *model.GRPCRunManifest) { m.SchemaDigest = "PRIVATE_DIGEST" },
		func(m *model.GRPCRunManifest) { m.RecordingID = "PRIVATE_RECORDING" },
		func(m *model.GRPCRunManifest) { m.Operators = []string{"PRIVATE_OPERATOR"} },
		func(m *model.GRPCRunManifest) { m.MaxTests = -1 },
	} {
		altered := source
		manifest := *source.Campaign.Run
		change(&manifest)
		altered.Campaign.Run = &manifest
		if _, err := safeGRPCReportSnapshot(context.Background(), altered, source.Campaign.ID); err == nil {
			t.Fatal("invalid manifest accepted")
		}
	}
	source.Campaign.CompletionReason = "PRIVATE_REASON"
	safe, err = safeGRPCReportSnapshot(context.Background(), source, source.Campaign.ID)
	if err != nil || safe.Campaign.CompletionReason != "" {
		t.Fatal("arbitrary completion text was exported", err)
	}
}

func TestNativeReportPreservesKnownRunAlgorithmHistory(t *testing.T) {
	for _, algorithm := range []string{"grpc-mutations/1", "grpc-mutations/2"} {
		t.Run(algorithm, func(t *testing.T) {
			snapshot := nativeReportSnapshot()
			snapshot.Campaign.Run = nativeReportManifest(snapshot.Campaign.ID, algorithm)
			s := NewEphemeral(Config{GRPCReports: &nativeReportStore{snapshot: &snapshot}})
			t.Cleanup(func() { _ = s.Close(context.Background()) })
			for _, format := range []string{"json", "html", "csv", "markdown", "pdf"} {
				out, err := s.CampaignReport(context.Background(), CampaignReportInput{CampaignID: snapshot.Campaign.ID, Protocol: "grpc", Options: findingreport.CampaignOptions{Format: format}})
				if err != nil || out == nil {
					t.Fatalf("%s rejected historical algorithm %s: %v", format, algorithm, err)
				}
				if format == "pdf" {
					if _, err := out.ContentBytes(); err != nil {
						t.Fatal(err)
					}
				} else if !strings.Contains(out.Content, algorithm) {
					t.Fatalf("%s omitted the saved algorithm version", format)
				}
				if format == "json" {
					var document findingreport.GRPCCampaignDocument
					if err := json.Unmarshal([]byte(out.Content), &document); err != nil {
						t.Fatal(err)
					}
					if document.Campaign.Run == nil || document.Campaign.Run.AlgorithmVersion != algorithm || document.Campaign.Run.Seed != snapshot.Campaign.Run.Seed {
						t.Fatal("export rewrote the historical run manifest")
					}
				}
			}
			if snapshot.Campaign.Run.AlgorithmVersion != algorithm {
				t.Fatal("export mutated the saved algorithm version")
			}
		})
	}
}

func TestNativeReportRejectsUnknownRunAlgorithms(t *testing.T) {
	snapshot := nativeReportSnapshot()
	s := NewEphemeral(Config{GRPCReports: &nativeReportStore{snapshot: &snapshot}})
	t.Cleanup(func() { _ = s.Close(context.Background()) })
	for _, algorithm := range []string{"", "grpc-mutations/0", "grpc-mutations/3", "grpc-mutations/2-private"} {
		snapshot.Campaign.Run = nativeReportManifest(snapshot.Campaign.ID, algorithm)
		out, err := s.CampaignReport(context.Background(), CampaignReportInput{CampaignID: snapshot.Campaign.ID, Protocol: "grpc", Options: findingreport.CampaignOptions{Format: "json"}})
		if err == nil || out != nil {
			t.Fatalf("unknown run algorithm %q was exported", algorithm)
		}
	}
}
