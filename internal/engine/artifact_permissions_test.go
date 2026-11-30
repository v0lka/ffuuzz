package engine

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/rs/zerolog"

	"ffuuzz/internal/anomaly"
	"ffuuzz/internal/model"
)

func TestArtifactPrivatePermissionsAndPayload(t *testing.T) {
	for _, tc := range []struct {
		name              string
		existingDirectory bool
		existingArtifact  bool
		existingTemporary bool
	}{
		{name: "new"},
		{name: "existing_directory", existingDirectory: true},
		{name: "existing_artifact", existingDirectory: true, existingArtifact: true},
		{name: "existing_temporary", existingDirectory: true, existingArtifact: true, existingTemporary: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			directory := filepath.Join(root, "campaign")
			file := filepath.Join(directory, "finding.json")
			if tc.existingDirectory {
				if err := os.MkdirAll(directory, 0755); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(directory, 0755); err != nil {
					t.Fatal(err)
				}
			}
			for _, initial := range []struct {
				path   string
				create bool
			}{
				{file, tc.existingArtifact}, {file + ".tmp", tc.existingTemporary},
			} {
				if initial.create {
					if err := os.WriteFile(initial.path, []byte("old evidence"), 0644); err != nil {
						t.Fatal(err)
					}
					if err := os.Chmod(initial.path, 0644); err != nil {
						t.Fatal(err)
					}
				}
			}
			var created *model.Artifact
			artifacts := &mockArtifactStore{publicationFn: func(_ context.Context, a model.Artifact) error {
				created = &a
				return nil
			}}
			worker := NewWorker(WorkerConfig{
				CampaignID: "campaign", ArtifactDir: root, BaseURL: "http://example.test",
				Artifacts: artifacts, Logger: zerolog.Nop(),
			})
			session := model.RecordingSession{ID: "session", Entries: []model.Exchange{
				{RequestID: "request", Request: model.RequestData{
					Method: "POST", Path: "/test", BodyB64: "dG9rZW4=",
					Headers: map[string][]string{"Cookie": {"session=sentinel-secret"}},
				}},
			}}
			if err := worker.evidenceForTest().writeArtifact(context.Background(), "finding", session, anomaly.AnomalyHit{
				Type: model.FindingTimeout, Method: "POST", Endpoint: "/test",
			}, 42, []string{"op"}); err != nil {
				t.Fatal(err)
			}
			for _, expected := range []struct {
				path string
				mode os.FileMode
			}{
				{directory, 0700}, {file, 0600},
			} {
				info, err := os.Stat(expected.path)
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode().Perm() != expected.mode {
					t.Errorf("%s permissions=%#o, want %#o", filepath.Base(expected.path), info.Mode().Perm(), expected.mode)
				}
			}
			data, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			var payload model.ArtifactPayload
			if err := json.Unmarshal(data, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.FindingID != "finding" || payload.CampaignID != "campaign" || payload.MutationSeed != 42 || len(payload.Session.Entries) != 1 {
				t.Fatalf("artifact metadata changed: %#v", payload)
			}
			request := payload.Session.Entries[0].Request
			if request.BodyB64 != "dG9rZW4=" || len(request.Headers["Cookie"]) != 1 || request.Headers["Cookie"][0] != "session=sentinel-secret" {
				t.Fatal("raw evidence was changed")
			}
			if created == nil || created.FilePath != "campaign/finding.json" || created.SizeBytes != int64(len(data)) {
				t.Fatalf("artifact store was not updated correctly: %#v", created)
			}
			if _, err := os.Stat(file + ".tmp"); !os.IsNotExist(err) {
				t.Fatalf("temporary file remains after publication: %v", err)
			}
		})
	}
}
