package recorder

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"ffuuzz/internal/endpoint"
	"ffuuzz/internal/model"
	"github.com/rs/zerolog"
)

type postcommitStore struct {
	mu     sync.Mutex
	rows   map[string][]model.Exchange
	merges int
	write  func(context.Context, model.RecordingSession) error
}

func (s *postcommitStore) FindOrAppend(ctx context.Context, sess model.RecordingSession) (string, bool, error) {
	if s.write != nil {
		if err := s.write(ctx, sess); err != nil {
			return "", false, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[sess.Target.Path] = append(s.rows[sess.Target.Path], sess.Entries...)
	return sess.Target.Path, true, nil
}

func (s *postcommitStore) MergeRecordings(_ context.Context, _ endpoint.Origin, sources []string, target string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.merges++
	count := 0
	for path, entries := range s.rows {
		for _, source := range sources {
			if path == source || strings.HasPrefix(path, source+"/") {
				resolved := target + strings.TrimPrefix(path, source)
				s.rows[resolved] = append(s.rows[resolved], entries...)
				delete(s.rows, path)
				count += len(entries)
				break
			}
		}
	}
	return count, nil
}

func (*postcommitStore) ReadCataloguePage(context.Context, *endpoint.CataloguePath, int) (endpoint.CataloguePage, error) {
	return endpoint.CataloguePage{}, nil
}

func postcommitTx(id, path string) *TxRecord {
	return &TxRecord{RequestID: id, Time: time.Now(), Method: "GET", URL: "http://catalog.test" + path, RespStatus: 200}
}

func TestDBRecorderReconcilesConcurrentCommitsAndFutureWriters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		blocked, release := make(chan string, 4), make(chan struct{})
		store := &postcommitStore{rows: make(map[string][]model.Exchange), write: func(ctx context.Context, sess model.RecordingSession) error {
			if strings.HasPrefix(sess.Entries[0].RequestID, "blocked-") {
				blocked <- sess.Target.Path
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		}}
		resolver := endpoint.NewResolver(store, zerolog.Nop())
		defer func() { _ = resolver.Close(context.Background()) }()
		rec := NewDBRecorder(store, resolver, zerolog.Nop())
		for _, path := range []string{"/api/alpha", "/api/beta"} {
			if err := rec.Record(postcommitTx(path, path)); err != nil {
				t.Fatal(err)
			}
		}
		done := make(chan error, 2)
		for _, path := range []string{"/api/alpha", "/api/delta"} {
			go func() { done <- rec.Record(postcommitTx("blocked-"+path, path)) }()
			<-blocked
		}
		if err := rec.Record(postcommitTx("trigger", "/api/gamma")); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		store.mu.Lock()
		if store.merges != 0 {
			t.Error("merge passed an uncommitted capture")
		}
		store.mu.Unlock()
		close(release)
		for range 2 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		store.mu.Lock()
		if len(store.rows) != 1 || len(store.rows["/api/{_}"]) != 5 || store.merges == 0 {
			t.Error("concurrent commit retained a stale literal", store.rows, store.merges)
		}
		store.mu.Unlock()

		// These writers begin after the original merge has completed.
		for _, path := range []string{"/api/epsilon/detail", "/api/zeta/detail"} {
			go func() { done <- rec.Record(postcommitTx("future-"+path, path)) }()
		}
		for range 2 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		synctest.Wait()
		store.mu.Lock()
		defer store.mu.Unlock()
		if len(store.rows) != 2 || len(store.rows["/api/{_}/detail"]) != 2 {
			t.Fatal("future writers escaped the completed collapse", store.rows)
		}
		for _, ex := range store.rows["/api/{_}/detail"] {
			if ex.Request.Path != "/api/epsilon/detail" && ex.Request.Path != "/api/zeta/detail" {
				t.Error("catalogue normalization changed the wire path", ex.Request.Path)
			}
		}
	})
}

func TestDBRecorderDoesNotObserveRejectedWrites(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &postcommitStore{rows: make(map[string][]model.Exchange), write: func(context.Context, model.RecordingSession) error {
			return errors.New("write rejected")
		}}
		resolver := endpoint.NewResolver(store, zerolog.Nop())
		defer func() { _ = resolver.Close(context.Background()) }()
		rec := NewDBRecorder(store, resolver, zerolog.Nop())
		for _, path := range []string{"/api/alpha", "/api/beta", "/api/gamma"} {
			if err := rec.Record(postcommitTx(path, path)); err == nil {
				t.Fatal("rejected write reported success")
			}
		}
		synctest.Wait()
		if store.merges != 0 {
			t.Fatal("failed captures triggered a collapse", store.merges)
		}
		store.write = nil
		if err := rec.Record(postcommitTx("saved", "/api/delta")); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		if len(store.rows["/api/delta"]) != 1 {
			t.Fatal("failed captures changed subsequent normalization", store.rows)
		}
	})
}
