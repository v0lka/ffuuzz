package operations

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/model"
)

type recordingCommandStore struct {
	RecordingStore
	RecordingCatalog
	session   *model.RecordingSession
	deleted   bool
	deleteErr error
	writes    int
	prefix    string
}

func (r *recordingCommandStore) GetByID(_ context.Context, _ string, entries bool, maxBody int) (*model.RecordingSession, error) {
	if entries || maxBody != 0 {
		panic("local export requested a partial body")
	}
	if r.session == nil {
		return nil, nil
	}
	copy := *r.session
	copy.EntryCount = len(copy.Entries)
	copy.Entries = nil
	return &copy, nil
}
func (r *recordingCommandStore) CURLExchanges(_ context.Context, _ string, requestID string, index int) ([]model.Exchange, error) {
	var entries []model.Exchange
	if r.session == nil {
		return entries, nil
	}
	if index >= 0 {
		if index < len(r.session.Entries) {
			entries = append(entries, r.session.Entries[index])
		}
	} else {
		for _, entry := range r.session.Entries {
			if requestID == "" || entry.RequestID == requestID {
				entries = append(entries, entry)
				if len(entries) == 2 {
					break
				}
			}
		}
	}
	return entries, nil
}
func (r *recordingCommandStore) Delete(context.Context, string) (bool, error) {
	r.writes++
	return r.deleted, r.deleteErr
}
func (r *recordingCommandStore) DeleteByPrefix(_ context.Context, scheme, host string, port int, prefix string) (int64, error) {
	if scheme != "https" || host != "::1" || port != 8443 {
		panic("origin changed")
	}
	r.prefix = prefix
	r.writes++
	return 2, r.deleteErr
}
func (r *recordingCommandStore) WalkExport(ctx context.Context, filter model.RecordingFilter, visit func(model.RecordingSession, *model.Exchange) error) error {
	prefix := filter.PathPrefix
	r.prefix = prefix
	return visit(*r.session, &r.session.Entries[0])
}

func TestRecordingDeletionRulesWorkWithoutHTTP(t *testing.T) {
	const id = "11111111-1111-1111-1111-111111111111"
	cause := errors.New("private storage failure")
	for _, tt := range []struct {
		name, code string
		deleted    bool
		deleteErr  error
		writes     int
	}{
		{"invalid", "INVALID_ID", true, nil, 0},
		{"busy", "IN_USE", false, errors.Join(cause, model.ErrRecordingsInUse), 1},
		{"delete failed", "DELETE_FAILED", false, cause, 1},
		{"quota", "STORAGE_LIMIT", false, model.ErrStorageLimit, 1},
		{"missing", "NOT_FOUND", false, nil, 1},
		{"deleted", "", true, nil, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			store := &recordingCommandStore{deleted: tt.deleted, deleteErr: tt.deleteErr}
			s := NewEphemeral(Config{Recordings: store})
			defer func() { _ = s.Close(context.Background()) }()
			selected := id
			if tt.name == "invalid" {
				selected = "invalid"
			}
			err := s.DeleteRecording(context.Background(), selected)
			if tt.code == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if e := PublicError(err); e.Code != tt.code || strings.Contains(e.Message, "private") {
				t.Fatalf("%+v", e)
			}
			if store.writes != tt.writes {
				t.Fatal("wrong number of writes", store.writes)
			}
			if tt.deleteErr == cause && !errors.Is(err, cause) {
				t.Fatal("storage cause lost")
			}
		})
	}
}

func TestRecordingPrefixAndStreamingShareLiteralSelection(t *testing.T) {
	original := model.RecordingSession{ID: "recording", Entries: []model.Exchange{{RequestID: "probe", Request: model.RequestData{Method: "POST", Path: "/p", BodyB64: "YWJj"}}}}
	store := &recordingCommandStore{session: &original}
	s := NewEphemeral(Config{Recordings: store})
	defer func() { _ = s.Close(context.Background()) }()
	input := RecordingPrefixInput{Scheme: "https", Host: "::1", Port: "8443", PathPrefix: `/a\_%`}
	n, err := s.DeleteRecordingsByPrefix(context.Background(), input)
	if err != nil || n != 2 || store.prefix != input.PathPrefix {
		t.Fatal(n, store.prefix, err)
	}
	var out bytes.Buffer
	if err := s.WriteRecordingsExport(context.Background(), &out, RecordingFilterInput{Host: input.Host, PathPrefix: input.PathPrefix}); err != nil {
		t.Fatal(err)
	}
	if store.prefix != input.PathPrefix {
		t.Fatal("export selector changed", store.prefix)
	}
	var exported struct {
		Sessions []model.RecordingSession `json:"sessions"`
	}
	if err := json.Unmarshal(out.Bytes(), &exported); err != nil {
		t.Fatal(err)
	}
	if len(exported.Sessions) != 1 || len(exported.Sessions[0].Entries) != 1 || exported.Sessions[0].Entries[0].Request.BodyB64 != "YWJj" {
		t.Fatal(out.String())
	}
	if len(original.Entries) != 1 {
		t.Fatal("export changed the source")
	}
	store.deleteErr = errors.Join(errors.New("wrapped"), model.ErrRecordingsInUse)
	if _, err := s.DeleteRecordingsByPrefix(context.Background(), input); PublicError(err).Code != "IN_USE" {
		t.Fatal(err)
	}
	before := store.writes
	input.Port = "bad"
	if _, err := s.DeleteRecordingsByPrefix(context.Background(), input); PublicError(err).Code != "INVALID_PORT" || store.writes != before {
		t.Fatal("invalid selection reached storage", err)
	}
}

func TestCURLServicePreservesFullLocalRequestAndExplicitSelection(t *testing.T) {
	body := base64.StdEncoding.EncodeToString(bytes.Repeat([]byte{0, 1, 2, 255}, 3000))
	store := &recordingCommandStore{session: &model.RecordingSession{
		Target:  model.TargetInfo{Scheme: "https", Host: "::1", Port: 8443},
		Entries: []model.Exchange{{RequestID: "login"}, {RequestID: "probe", Request: model.RequestData{Method: "POST", Path: "/p", BodyB64: body}}},
	}}
	s := NewEphemeral(Config{Recordings: store})
	defer func() { _ = s.Close(context.Background()) }()
	const id = "11111111-1111-1111-1111-111111111111"
	out, err := s.RecordingCURL(context.Background(), id, CURLSelection{RequestID: "probe"})
	if err != nil || out.RequestID != "probe" || len(out.Files) != 1 || out.Files[0].ContentB64 != body || !strings.Contains(out.Command, "https://[::1]:8443/p") || len(out.Limitations) == 0 {
		t.Fatalf("%+v %v", out, err)
	}
	emptyIndex := ""
	if _, err := s.RecordingCURL(context.Background(), id, CURLSelection{ExchangeIndex: &emptyIndex}); PublicError(err).Code != "INVALID_SELECTOR" {
		t.Fatal("explicit empty index fell back to another exchange", err)
	}
	store.session.Entries[0].RequestID = "probe"
	if _, err := s.RecordingCURL(context.Background(), id, CURLSelection{RequestID: "probe"}); PublicError(err).Code != "AMBIGUOUS_REQUEST" {
		t.Fatal(err)
	}
	if store.writes != 0 {
		t.Fatal("export modified storage")
	}
}

func TestArtifactAndCURLServiceRetainPublicationAndIdentityChecks(t *testing.T) {
	const id = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	dir := t.TempDir()
	data := []byte("{\"finding_id\":\"" + id + "\",\"target\":{\"base_url\":\"https://target.test\"},\"session\":{\"entries\":[{\"request\":{\"method\":\"GET\",\"path\":\"/probe\"}}]},\"legacy_extension\":true}\n")
	if err := os.WriteFile(filepath.Join(dir, "published.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	artifact := model.Artifact{FindingID: id, FilePath: "published.json", State: "READY", SizeBytes: int64(len(data)), SHA256: artifactio.Digest(data)}
	s := NewEphemeral(Config{ArtifactDir: dir, Artifacts: reportArtifactStoreFunc(func(_ context.Context, selected string) (*model.Artifact, error) {
		if selected != id {
			t.Fatal("noncanonical lookup", selected)
		}
		return &artifact, nil
	})})
	defer func() { _ = s.Close(context.Background()) }()
	raw, err := s.FindingArtifactData(context.Background(), id)
	if err != nil || !bytes.Equal(raw, data) {
		t.Fatal(string(raw), err)
	}
	curl, err := s.FindingCURL(context.Background(), strings.ToUpper(id), CURLSelection{})
	if err != nil || !strings.Contains(curl.Command, "target.test/probe") {
		t.Fatal(curl, err)
	}
	artifact.FindingID = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
	artifact.FilePath = "../outside"
	if _, err := s.FindingCURL(context.Background(), id, CURLSelection{}); PublicError(err).Code != "INVALID_ARTIFACT" {
		t.Fatal("row identity must be checked before file access", err)
	}
	artifact.FindingID = id
	artifact.FilePath = "published.json"
	artifact.SHA256 = strings.Repeat("0", 64)
	if _, err := s.FindingArtifactData(context.Background(), id); PublicError(err).Code != "ARTIFACT_UNAVAILABLE" {
		t.Fatal("changed evidence accepted", err)
	}
}

func TestRecordingManagementCapabilitiesAreOptional(t *testing.T) {
	s := NewEphemeral(Config{})
	defer func() { _ = s.Close(context.Background()) }()
	if err := s.DeleteRecording(context.Background(), "11111111-1111-1111-1111-111111111111"); PublicError(err).Code != "UNAVAILABLE" {
		t.Fatal(err)
	}
	if _, err := s.Recordings(context.Background(), RecordingFilterInput{}, 50, 0); PublicError(err).Code != "UNAVAILABLE" {
		t.Fatal(err)
	}
	if _, err := s.FindingArtifactData(context.Background(), "11111111-1111-1111-1111-111111111111"); PublicError(err).Code != "UNAVAILABLE" {
		t.Fatal(err)
	}
}
