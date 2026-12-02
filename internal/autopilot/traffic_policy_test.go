package autopilot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"ffuuzz/internal/autopilot/contract"
)

type unreadablePolicyStore struct{ contract.Store }

func (unreadablePolicyStore) GetSnapshot(context.Context, string, string) (*contract.Snapshot, error) {
	return nil, errors.New("PRIVATE_STORAGE_FAILURE")
}

func TestTrafficPolicyReaderReusesOnlyVerifiedContent(t *testing.T) {
	f := foundation(t, true, 1)
	read := f.service.trafficPolicyReader(f.id)
	first, err := read(context.Background(), f.constraints)
	if err != nil {
		t.Fatal(err)
	}
	second, err := read(context.Background(), f.constraints)
	if err != nil || second != first {
		t.Fatal("unchanged policy was parsed again", err)
	}
	// A different digest cannot reuse the old parse, even if a broken adapter
	// returns different bytes under the same immutable snapshot identity.
	f.store.mu.Lock()
	snapshot := f.store.snapshots[f.id+f.constraints]
	snapshot.Content = []byte(strings.Replace(fixturePolicy, `"/api"`, `"/api/only"`, 1))
	sum := sha256.Sum256(snapshot.Content)
	snapshot.SHA256 = hex.EncodeToString(sum[:])
	f.store.snapshots[f.id+f.constraints] = snapshot
	f.store.mu.Unlock()
	third, err := read(context.Background(), f.constraints)
	request, _ := http.NewRequest("GET", "http://fixture.test/api", nil)
	if err != nil || third == first || third.AuthorizeRequest(request, nil) == nil || first.AuthorizeRequest(request, nil) != nil {
		t.Fatal("different content reused or changed a retained policy", err)
	}
}

func TestTrafficPolicyReaderNeverUsesCacheAfterFailedValidation(t *testing.T) {
	for _, mode := range []string{"missing", "expired", "unavailable", "foreign_task", "foreign_id", "kind", "digest", "invalid_json", "read_failure", "ownership", "canceled", "shutdown"} {
		t.Run(mode, func(t *testing.T) {
			f := foundation(t, true, 1)
			read := f.service.trafficPolicyReader(f.id)
			if _, err := read(context.Background(), f.constraints); err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			f.store.mu.Lock()
			snapshot := f.store.snapshots[f.id+f.constraints]
			switch mode {
			case "expired":
				snapshot.ExpiresAt = time.Now().Add(-time.Second)
			case "unavailable":
				snapshot.Available = false
			case "foreign_task":
				snapshot.TaskID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
			case "foreign_id":
				snapshot.ID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
			case "kind":
				snapshot.Kind = "input"
			case "digest":
				snapshot.Content = []byte(`{}`)
			case "invalid_json":
				snapshot.Content = []byte(`{}`)
				sum := sha256.Sum256(snapshot.Content)
				snapshot.SHA256 = hex.EncodeToString(sum[:])
			}
			f.store.snapshots[f.id+f.constraints] = snapshot
			if mode == "missing" {
				delete(f.store.snapshots, f.id+f.constraints)
			}
			f.store.mu.Unlock()
			switch mode {
			case "read_failure":
				f.service.store = unreadablePolicyStore{f.store}
			case "ownership":
				f.service.owner = func(context.Context) error { return contract.ErrOwnership }
			case "canceled":
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
			case "shutdown":
				f.service.BeginShutdown()
			}
			if parsed, err := read(ctx, f.constraints); err == nil || parsed != nil || strings.Contains(err.Error(), "PRIVATE_STORAGE_FAILURE") {
				t.Fatal("a failed check fell back to cached authority", parsed, err)
			}
		})
	}
}

func TestTrafficPolicyReaderKeepsConcurrentApprovalsSeparate(t *testing.T) {
	f := foundation(t, true, 1)
	narrow := addPolicy(t, f, strings.Replace(fixturePolicy, `"/api"`, `"/api/only"`, 1))
	read := f.service.trafficPolicyReader(f.id)
	request, _ := http.NewRequest("GET", "http://fixture.test/api", nil)
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			ref := f.constraints
			if i%2 != 0 {
				ref = narrow
			}
			for range 8 {
				parsed, err := read(context.Background(), ref)
				if err != nil {
					t.Error(err)
					return
				}
				if allowed := parsed.AuthorizeRequest(request, nil) == nil; allowed != (ref == f.constraints) {
					t.Error("a concurrent lookup returned another approval's rules")
				}
			}
		})
	}
	wg.Wait()
}
