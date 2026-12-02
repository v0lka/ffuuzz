package operations

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"ffuuzz/internal/model"
	"github.com/google/uuid"
)

type selectionCampaignStore struct{ creationCampaignStore }

func (s *selectionCampaignStore) GetByID(ctx context.Context, id string) (*model.Campaign, error) {
	return (actionCampaignStore{}).GetByID(ctx, id)
}
func (s *selectionCampaignStore) Update(_ context.Context, id string, _ time.Time, edit model.CampaignEdit) error {
	s.explicit++
	s.saved = &model.Campaign{ID: id, RecordingIDs: *edit.RecordingIDs}
	return s.err
}

func TestCampaignSelectionRulesOnCreateAndEdit(t *testing.T) {
	const first = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
	const missing = "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
	failure := errors.New("private database error")
	for _, edit := range []bool{false, true} {
		for _, tc := range []struct {
			name  string
			ids   []string
			code  string
			reads int
			err   error
		}{
			{"empty", []string{}, "NO_RECORDINGS", 0, nil},
			{"malformed", []string{"invalid"}, "INVALID_RECORDINGS", 0, nil},
			{"empty_id", []string{""}, "INVALID_RECORDINGS", 0, nil},
			{"duplicate", []string{first, first}, "INVALID_RECORDINGS", 0, nil},
			{"canonical_duplicate", []string{first, strings.ToUpper(first)}, "INVALID_RECORDINGS", 0, nil},
			{"compact_duplicate", []string{first, strings.ReplaceAll(first, "-", "")}, "INVALID_RECORDINGS", 0, nil},
			{"too_many", make([]string, 1001), "NO_RECORDINGS", 0, nil},
			{"missing", []string{first, missing}, "RECORDING_NOT_FOUND", 1, nil},
			{"lookup_failure", []string{first}, "CHECK_FAILED", 1, failure},
			{"valid", []string{strings.ToUpper(first)}, "", 1, nil},
		} {
			if edit && tc.name == "too_many" {
				continue
			}
			mode := "create"
			if edit {
				mode = "edit"
			}
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				campaigns := &selectionCampaignStore{}
				recordings := &creationRecordingStore{missing: missing, err: tc.err}
				s := NewEphemeral(Config{Campaigns: campaigns, Recordings: recordings})
				defer func() { _ = s.Close(context.Background()) }()
				var c *model.Campaign
				var err error
				code := tc.code
				if edit {
					if tc.name == "empty" {
						code = ""
					}
					c, err = s.EditCampaign(context.Background(), first, EditCampaignInput{RecordingIDs: &tc.ids})
				} else {
					c, err = s.createCampaignForTest(context.Background(), CreateCampaignInput{Name: "test", RecordingIDs: tc.ids, Config: creationConfig()})
				}
				if code == "" {
					if err != nil || c == nil || campaigns.explicit != 1 {
						t.Fatal(c, err, campaigns.explicit)
					}
					if len(tc.ids) > 0 && !reflect.DeepEqual(c.RecordingIDs, []string{first}) {
						t.Fatal(c.RecordingIDs)
					}
				} else if err == nil || PublicError(err).Code != code || campaigns.saved != nil {
					t.Fatal(c, err, campaigns.saved)
				}
				if recordings.reads != tc.reads {
					t.Fatal("metadata reads", recordings.reads, tc.reads)
				}
				if tc.err != nil && !errors.Is(err, tc.err) {
					t.Fatal("lost database cause", err)
				}
			})
		}
	}
}

func TestCampaignSelectionKeepsOrderOwnershipAndOneBatchAtLimit(t *testing.T) {
	ids := make([]string, 1000)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	original := append([]string{}, ids...)
	records := &creationRecordingStore{}
	s := NewEphemeral(Config{Campaigns: &creationCampaignStore{}, Recordings: records})
	defer func() { _ = s.Close(context.Background()) }()
	cfg := creationConfig()
	cfg.Target.BaseURL = ""
	c, err := s.prepareCampaign(context.Background(), CreateCampaignInput{Name: "kept", RecordingIDs: ids, Config: cfg}, nil)
	if err != nil || records.reads != 1 || !reflect.DeepEqual(c.RecordingIDs, original) || c.Config.Target.BaseURL != "https://"+original[0]+".test:443" {
		t.Fatalf("selection mismatch: err=%v reads=%d", err, records.reads)
	}
	ids[0] = uuid.NewString()
	if !reflect.DeepEqual(c.RecordingIDs, original) {
		t.Fatal("campaign aliases caller selection")
	}
}

type completedCampaignStore struct{ commandCampaignStore }

func (s completedCampaignStore) GetByID(ctx context.Context, id string) (*model.Campaign, error) {
	c, err := s.commandCampaignStore.GetByID(ctx, id)
	old := time.Unix(100, 0).UTC()
	if c.Status == model.CampaignRunning {
		c.FinishedAt = nil
	} else {
		c.FinishedAt = &old
	}
	return c, err
}
func TestRestartResponseClearsPreviousCompletion(t *testing.T) {
	for _, status := range []model.CampaignStatus{model.CampaignStopped, model.CampaignFinished, model.CampaignFailed} {
		current := status
		s := NewEphemeral(Config{Campaigns: completedCampaignStore{commandCampaignStore{current: &current}}, Runner: &commandRunner{transition: func(next model.CampaignStatus) { current = next }}})
		receipt, err := s.SubmitCampaignStart(context.Background(), CampaignAction{CampaignID: canonicalCampaignID, RequestKey: "restart"})
		if err != nil {
			t.Fatal(err)
		}
		if done := awaitGRPCOperation(t, s, receipt.ID); done.Status != "COMPLETED" {
			t.Fatal("restart failed", done)
		}
		c, err := s.Campaign(context.Background(), canonicalCampaignID)
		if err != nil || c.FinishedAt != nil || c.Status != model.CampaignRunning {
			t.Fatal(c, err)
		}
		_ = s.Close(context.Background())
	}
}

func TestCampaignEditKeepsLargeFilteredSelection(t *testing.T) {
	ids := make([]string, 1001)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	original := append([]string{}, ids...)
	records := &creationRecordingStore{}
	campaigns := &selectionCampaignStore{}
	s := NewEphemeral(Config{Campaigns: campaigns, Recordings: records})
	defer func() { _ = s.Close(context.Background()) }()
	c, err := s.EditCampaign(context.Background(), "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa", EditCampaignInput{RecordingIDs: &ids})
	if err != nil || records.reads != 1 || !reflect.DeepEqual(c.RecordingIDs, original) {
		t.Fatal("large filter selection changed", err, records.reads)
	}
	ids[0] = uuid.NewString()
	if !reflect.DeepEqual(c.RecordingIDs, original) {
		t.Fatal("edit aliases caller IDs")
	}
}
