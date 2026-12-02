package operations

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
)

type creationCampaignStore struct {
	CampaignStore
	saved              *model.Campaign
	explicit, filtered int
	prefix             string
	err                error
}

func (s *creationCampaignStore) Create(_ context.Context, c model.Campaign) error {
	s.explicit++
	s.saved = &c
	return s.err
}
func (s *creationCampaignStore) CreateWithFilter(_ context.Context, c model.Campaign, _, _ string, _ int, prefix string) (int, error) {
	s.filtered++
	s.saved = &c
	s.prefix = prefix
	return 2, s.err
}
func (*creationCampaignStore) Update(context.Context, string, time.Time, model.CampaignEdit) error {
	return nil
}
func (*creationCampaignStore) AddRecordingsByFilter(context.Context, string, string, string, int, string) (int, error) {
	return 0, nil
}

type creationRecordingStore struct {
	RecordingStore
	reads   int
	missing string
	err     error
}

func (s *creationRecordingStore) GetByIDs(_ context.Context, ids []string) ([]model.RecordingSession, error) {
	s.reads++
	if s.err != nil {
		return nil, s.err
	}
	var out []model.RecordingSession
	// Deliberately reverse database order: callers must follow selected ID order.
	for i := len(ids) - 1; i >= 0; i-- {
		id := ids[i]
		if id != s.missing {
			out = append(out, model.RecordingSession{ID: id, Target: model.TargetInfo{Scheme: "https", Host: id + ".test", Port: 443}})
		}
	}
	return out, nil
}

func creationConfig() model.CampaignConfig {
	return model.CampaignConfig{Target: model.TargetURL{BaseURL: "https://explicit.test/path"}, Limits: model.CampaignLimits{Workers: 1, RPS: 2, MaxTests: 3, ReqTimeoutMs: 1000}}
}

func TestCampaignCreationRejectsInvalidInputBeforePersistence(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		in         CreateCampaignInput
	}{
		{"empty_name", "INVALID_NAME", CreateCampaignInput{RecordingIDs: []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}, Config: creationConfig()}},
		{"long_name", "NAME_TOO_LONG", CreateCampaignInput{Name: strings.Repeat("я", 128), RecordingIDs: []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}, Config: creationConfig()}},
		{"no_ids", "NO_RECORDINGS", CreateCampaignInput{Name: "test", Config: creationConfig()}},
		{"too_many_ids", "NO_RECORDINGS", CreateCampaignInput{Name: "test", RecordingIDs: make([]string, 1001), Config: creationConfig()}},
		{"empty_id", "INVALID_RECORDINGS", CreateCampaignInput{Name: "test", RecordingIDs: []string{""}, Config: creationConfig()}},
		{"duplicate_id", "INVALID_RECORDINGS", CreateCampaignInput{Name: "test", RecordingIDs: []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}, Config: creationConfig()}},
		{"long_id", "INVALID_RECORDINGS", CreateCampaignInput{Name: "test", RecordingIDs: []string{strings.Repeat("x", 256)}, Config: creationConfig()}},
		{"missing_id", "RECORDING_NOT_FOUND", CreateCampaignInput{Name: "test", RecordingIDs: []string{"cccccccc-cccc-4ccc-8ccc-cccccccccccc"}, Config: creationConfig()}},
		{"invalid_config", "INVALID_CONFIG", CreateCampaignInput{Name: "test", RecordingIDs: []string{"aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}, Config: model.CampaignConfig{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			campaigns := &creationCampaignStore{}
			recordings := &creationRecordingStore{missing: "cccccccc-cccc-4ccc-8ccc-cccccccccccc"}
			s := NewEphemeral(Config{Campaigns: campaigns, Recordings: recordings})
			defer func() { _ = s.Close(context.Background()) }()
			c, err := s.createCampaignForTest(context.Background(), tc.in)
			if c != nil || err == nil || PublicError(err).Code != tc.code || campaigns.explicit+campaigns.filtered != 0 {
				t.Fatalf("campaign=%+v error=%v saves=%d/%d", c, err, campaigns.explicit, campaigns.filtered)
			}
		})
	}
}

func TestCampaignPreparationAndBothCreationModes(t *testing.T) {
	campaigns := &creationCampaignStore{}
	recordings := &creationRecordingStore{}
	s := NewEphemeral(Config{Campaigns: campaigns, Recordings: recordings})
	defer func() { _ = s.Close(context.Background()) }()
	in := CreateCampaignInput{Name: "kept", RecordingIDs: []string{"bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"}, Config: creationConfig()}
	prepared, err := s.prepareCampaign(context.Background(), in, nil)
	if err != nil || campaigns.saved != nil || !reflect.DeepEqual(prepared.Config, in.Config) {
		t.Fatal(prepared, err)
	}
	explicit, err := s.createCampaignForTest(context.Background(), in)
	if err != nil || !reflect.DeepEqual(explicit.Config, in.Config) || !reflect.DeepEqual(explicit.RecordingIDs, in.RecordingIDs) {
		t.Fatal(explicit, err)
	}
	reads := recordings.reads
	quick, err := s.quickCreateCampaignForTest(context.Background(), "quick", CampaignRecordingFilter{Scheme: "https", Host: "::1", Port: 8443, PathPrefix: `/a_%\`})
	if err != nil || recordings.reads != reads || campaigns.explicit != 1 || campaigns.filtered != 1 || campaigns.prefix != `/a_%\` || quick.Config.Target.BaseURL != "https://[::1]:8443" || quick.Config.Limits.MaxTests != 10000 || quick.Progress == nil || len(quick.RecordingIDs) != 0 {
		t.Fatal(quick, err, campaigns)
	}
	// Quick filter creation has no dependency on a recording reader or a 1000-ID page.
	s.CampaignService.cfg.Recordings = nil
	if _, err := s.quickCreateCampaignForTest(context.Background(), "quick", CampaignRecordingFilter{Scheme: "http", Host: "example.test", Port: 80}); err != nil {
		t.Fatal(err)
	}
}

func TestCampaignFilterRulesMatchAddingRecordings(t *testing.T) {
	for _, tc := range []struct {
		filter CampaignRecordingFilter
		code   string
	}{
		{CampaignRecordingFilter{Scheme: "ftp", Host: "test", Port: 80}, "INVALID_SCHEME"},
		{CampaignRecordingFilter{Scheme: "http", Host: "test", Port: -1}, "INVALID_PORT"},
		{CampaignRecordingFilter{Scheme: "http", Host: strings.Repeat("x", 254), Port: 80}, "INVALID_HOST"},
	} {
		s := NewEphemeral(Config{Campaigns: &creationCampaignStore{}})
		_, quickErr := s.quickCreateCampaignForTest(context.Background(), "test", tc.filter)
		_, addErr := s.AddCampaignRecordings(context.Background(), "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", tc.filter)
		if quickErr == nil || addErr == nil || PublicError(quickErr).Code != tc.code || !reflect.DeepEqual(PublicError(quickErr), PublicError(addErr)) {
			t.Fatal(quickErr, addErr)
		}
		_ = s.Close(context.Background())
	}
}

func TestQuickCreationErrorIdentityAndCapabilities(t *testing.T) {
	for _, tc := range []struct {
		err  error
		code string
	}{
		{model.ErrNoMatchingRecordings, "NO_RECORDINGS"},
		{model.ErrStorageLimit, "STORAGE_LIMIT"},
		{errors.New("no recordings match the filter"), "CREATE_FAILED"},
	} {
		store := &creationCampaignStore{err: tc.err}
		s := NewEphemeral(Config{Campaigns: store})
		c, err := s.quickCreateCampaignForTest(context.Background(), "test", CampaignRecordingFilter{Scheme: "http", Host: "example.test", Port: 80})
		if c != nil || err == nil || PublicError(err).Code != tc.code {
			t.Fatal(c, err)
		}
		_ = s.Close(context.Background())
	}
	s := NewEphemeral(Config{Campaigns: actionCampaignStore{}})
	_, err := s.quickCreateCampaignForTest(context.Background(), "test", CampaignRecordingFilter{Scheme: "http", Host: "example.test", Port: 80})
	if err == nil || PublicError(err).Code != "UNAVAILABLE" {
		t.Fatal(err)
	}
	_ = s.Close(context.Background())
}

// Rule tests isolate preparation and persistence; transport tests exercise durable commands.
func (s *CampaignService) createCampaignForTest(ctx context.Context, in CreateCampaignInput) (*model.Campaign, error) {
	c, err := s.prepareCampaign(ctx, in, nil)
	if err != nil {
		return nil, err
	}
	return s.saveCampaign(ctx, c, nil)
}
func (s *CampaignService) quickCreateCampaignForTest(ctx context.Context, name string, filter CampaignRecordingFilter) (*model.Campaign, error) {
	c, err := s.prepareCampaign(ctx, CreateCampaignInput{Name: name, Config: quickCampaignConfig(filter)}, &filter)
	if err != nil {
		return nil, err
	}
	return s.saveCampaign(ctx, c, &filter)
}
