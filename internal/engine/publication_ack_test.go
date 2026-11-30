package engine

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"ffuuzz/internal/artifactio"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

type publicationAckStore struct {
	states  []string
	saved   model.Artifact
	offline bool
}

func (s *publicationAckStore) SetPublication(_ context.Context, a model.Artifact) error {
	s.states = append(s.states, a.State)
	if s.offline {
		return errors.New("storage unavailable")
	}
	s.saved = a
	if len(s.states) == 1 {
		return errors.New("commit acknowledgement lost")
	}
	return nil
}

// A lost acknowledgement must repeat SQL, never file publication or a FAILED receipt.
func TestArtifactPublicationLostAcknowledgementKeepsDurableEvidence(t *testing.T) {
	for _, queued := range []bool{false, true} {
		t.Run(map[bool]string{false: "synchronous", true: "batch"}[queued], func(t *testing.T) {
			store := &publicationAckStore{}
			dir, writes := t.TempDir(), 0
			publisher := &artifactPublisher{campaignID: "campaign", artifactDir: dir, artifacts: store, completions: newCompletionQueue(), logger: zerolog.Nop()}
			data := []byte(`{"finding_id":"finding"}`)
			var err error
			if queued {
				errs := publisher.publishArtifactBatch([]artifactJob{{findingID: "finding", data: data, deadline: time.Now().Add(time.Second)}}, func(items []artifactio.Publication) []error {
					writes++
					return []error{artifactio.Write(items[0].Context, dir, items[0].Path, items[0].Data)}
				})
				err = errs[0]
			} else {
				publisher.artifactWriter = func(ctx context.Context, path string, data []byte) error {
					writes++
					return artifactio.Write(ctx, dir, path, data)
				}
				err = publisher.publishArtifact(context.Background(), "finding", data)
			}
			if err != nil || writes != 1 || !reflect.DeepEqual(store.states, []string{"READY", "READY"}) {
				t.Fatal("publication repeated or downgraded", err, writes, store.states)
			}
			if _, err := artifactio.ReadVerified(context.Background(), dir, store.saved.FilePath, store.saved.SizeBytes, store.saved.SHA256); err != nil {
				t.Fatal("durable file cannot be read", err)
			}
		})
	}
}

// Runtime retries retain the small metadata receipt after the original write window ends.
func TestArtifactPublicationRetainsUnacknowledgedReceipt(t *testing.T) {
	store := &publicationAckStore{offline: true}
	queue := newCompletionQueue()
	writes := 0
	publisher := &artifactPublisher{campaignID: "campaign", artifacts: store, completions: queue, logger: zerolog.Nop(), artifactWriter: func(context.Context, string, []byte) error { writes++; return nil }}
	ctx, cancel := context.WithCancel(context.Background())
	if err := publisher.publishArtifact(ctx, "finding", []byte("evidence")); err == nil {
		t.Fatal("unacknowledged receipt reported as persisted")
	}
	cancel()
	store.offline = false
	if err := queue.Drain(context.Background()); err != nil {
		t.Fatal(err)
	}
	if writes != 1 || store.saved.State != "READY" || store.saved.SizeBytes != 8 || store.saved.SHA256 == "" {
		t.Fatal("outcome lost or filesystem repeated", writes, store.saved)
	}
	for _, state := range store.states {
		if state != "READY" {
			t.Fatal("durable file was downgraded", store.states)
		}
	}
}
