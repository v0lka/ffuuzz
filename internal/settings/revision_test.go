package settings

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestConcurrentRevisionUpdatesAcceptOnlyOneWriter(t *testing.T) {
	s := New(filepath.Join(t.TempDir(), ".env"), nil)
	view, err := s.Read(context.Background())
	if err != nil || len(view.Revision) != 64 {
		t.Fatalf("missing initial revision: %v", err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, value := range []int{17, 23} {
		wg.Go(func() {
			errs <- s.Save(context.Background(), Update{ExpectedRevision: &view.Revision, Workers: &value})
		})
	}
	wg.Wait()
	close(errs)
	accepted, conflicted := 0, 0
	for err := range errs {
		switch {
		case err == nil:
			accepted++
		case errors.Is(err, ErrChanged):
			conflicted++
		default:
			t.Fatal(err)
		}
	}
	if accepted != 1 || conflicted != 1 {
		t.Fatalf("accepted=%d conflicts=%d", accepted, conflicted)
	}
	current, err := s.Read(context.Background())
	if err != nil || current.Revision == view.Revision || current.Workers != 17 && current.Workers != 23 {
		t.Fatalf("wrong saved snapshot: %+v %v", current, err)
	}
	// A fresh observation permits another partial update without losing workers.
	rps := 71
	if err := s.Save(context.Background(), Update{ExpectedRevision: &current.Revision, RPS: &rps}); err != nil {
		t.Fatal(err)
	}
	final, err := s.Read(context.Background())
	if err != nil || final.Workers != current.Workers || final.RPS != rps {
		t.Fatalf("partial edit changed unrelated settings: %+v %v", final, err)
	}
}

func TestRevisionTracksExternalEditsAndFilePresence(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	s := New(path, nil)
	missing, err := s.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	empty, err := s.Read(context.Background())
	if err != nil || empty.Revision == missing.Revision {
		t.Fatalf("file presence not reflected: %v", err)
	}
	if err := os.WriteFile(path, []byte("# external edit\nFFUUZZ_WORKERS=19\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := s.Save(context.Background(), Update{ExpectedRevision: &empty.Revision}); !errors.Is(err, ErrChanged) {
		t.Fatalf("empty stale patch was not rejected: %v", err)
	}
	current, err := s.Read(context.Background())
	if err != nil || current.Workers != 19 {
		t.Fatal("external edit was overwritten", err)
	}
	// Another process lifetime cannot reuse an old token to infer saved secrets.
	restarted := New(path, nil)
	if err := restarted.Save(context.Background(), Update{ExpectedRevision: &current.Revision}); !errors.Is(err, ErrChanged) {
		t.Fatalf("old service revision accepted: %v", err)
	}
	blank := ""
	if err := s.Save(context.Background(), Update{ExpectedRevision: &blank}); !errors.Is(err, ErrChanged) {
		t.Fatalf("explicit empty token bypassed revision check: %v", err)
	}
}

func TestUnchangedReferencePreservesAssignmentSyntax(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	const initial = "# preserve expansion and comments\nFFUUZZ_ARTIFACT_DIR=${FFUUZZ_TEST_ROOT}/artifacts\nFFUUZZ_WORKERS=8\n"
	if err := os.WriteFile(path, []byte(initial), 0600); err != nil {
		t.Fatal(err)
	}
	s := New(path, nil)
	view, err := s.Read(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Save(context.Background(), Update{ExpectedRevision: &view.Revision, ArtifactDir: &view.ArtifactDir}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != initial {
		t.Fatal("no-op changed assignment syntax", err)
	}
	workers := 16
	if err := s.Save(context.Background(), Update{ExpectedRevision: &view.Revision, ArtifactDir: &view.ArtifactDir, Workers: &workers}); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(path)
	if err != nil || !strings.Contains(string(data), "FFUUZZ_ARTIFACT_DIR=${FFUUZZ_TEST_ROOT}/artifacts\n") || !strings.Contains(string(data), "FFUUZZ_WORKERS=16") {
		t.Fatal("unrelated edit changed reference syntax", err)
	}
}
