//go:build darwin || linux

package localdb

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func profileFixture(t *testing.T) string {
	t.Helper()
	profile, err := privateProfile(filepath.Join(t.TempDir(), "profile"))
	if err != nil {
		t.Fatal(err)
	}
	return profile
}

func TestProfileLeaseAndUnsafePaths(t *testing.T) {
	profile := profileFixture(t)
	lease, err := lockProfile(profile)
	if err != nil {
		t.Fatal(err)
	}
	if other, err := lockProfile(profile); !errors.Is(err, ErrBusy) {
		if other != nil {
			_ = unlockProfile(other)
		}
		t.Fatalf("second manager acquired profile: %v", err)
	}
	if err := unlockProfile(lease); err != nil {
		t.Fatal(err)
	}
	lease, err = lockProfile(profile)
	if err != nil {
		t.Fatalf("lease was not released: %v", err)
	}
	if err := unlockProfile(lease); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(profile, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := privateProfile(profile); !errors.Is(err, ErrPermission) {
		t.Fatalf("public profile accepted: %v", err)
	}
	info, err := os.Stat(profile)
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatal("unsafe profile was silently modified")
	}
	link := filepath.Join(t.TempDir(), "profile-link")
	if err := os.Symlink(profile, link); err != nil {
		t.Fatal(err)
	}
	if _, err := privateProfile(link); !errors.Is(err, ErrPermission) {
		t.Fatalf("symlink profile accepted: %v", err)
	}
}

func TestProfileLockDoesNotFollowSymlink(t *testing.T) {
	profile := profileFixture(t)
	target := filepath.Join(t.TempDir(), "untouched")
	if err := os.WriteFile(target, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(profile, ".profile.lock")); err != nil {
		t.Fatal(err)
	}
	if lease, err := lockProfile(profile); !errors.Is(err, ErrPermission) {
		if lease != nil {
			_ = unlockProfile(lease)
		}
		t.Fatalf("symlink lock accepted: %v", err)
	}
	data, err := os.ReadFile(target)
	if err != nil || string(data) != "preserve" {
		t.Fatal("symlink target changed")
	}
}

func TestMetadataIsPrivateAndAtomic(t *testing.T) {
	profile := profileFixture(t)
	path := filepath.Join(profile, "cluster.json")
	meta := clusterMetadata{Schema: 1, Major: 16, ProfileID: strings.Repeat("a", 64),
		AdminPassword: strings.Repeat("b", 64), AppPassword: strings.Repeat("c", 64),
		SystemIdentifier: "123456789", InitializedWith: "16.15", Complete: true}
	if !validCluster(meta) {
		t.Fatal("fixture metadata invalid")
	}
	if err := writePrivateJSON(path, meta); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatal("credentials not private")
	}
	var got clusterMetadata
	if err := readPrivateJSON(path, &got); err != nil || got != meta {
		t.Fatalf("metadata not readable: %v", err)
	}
	entries, err := os.ReadDir(profile)
	if err != nil || len(entries) != 1 {
		t.Fatal("temporary credentials left behind")
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := writePrivateJSON(path, meta); !errors.Is(err, ErrPermission) {
		t.Fatal("public metadata replaced")
	}
	if err := readPrivateJSON(path, &got); !errors.Is(err, ErrPermission) {
		t.Fatal("public metadata accepted")
	}
}

func existingClusterFixture(t *testing.T) *Manager {
	t.Helper()
	m := testManager(t)
	m.profile = profileFixture(t)
	m.manifest = runtimeManifest{Major: 16, Version: "16.15"}
	cluster := filepath.Join(m.profile, "cluster")
	if err := os.MkdirAll(filepath.Join(cluster, "pgdata"), 0o700); err != nil {
		t.Fatal(err)
	}
	meta := clusterMetadata{Schema: 1, Major: 16, ProfileID: strings.Repeat("a", 64),
		AdminPassword: strings.Repeat("b", 64), AppPassword: strings.Repeat("c", 64),
		SystemIdentifier: "123456789", InitializedWith: "16.15", Complete: true}
	if err := writePrivateJSON(filepath.Join(cluster, "cluster.json"), meta); err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"PG_VERSION": "16\n", "pg_hba.conf": authentication, "marker": "preserve"} {
		if err := os.WriteFile(filepath.Join(cluster, "pgdata", name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return m
}

func TestExistingClusterAndIncompleteBootstrapArePreserved(t *testing.T) {
	for _, scenario := range []string{"valid", "major mismatch", "authentication changed", "incomplete metadata", "incomplete bootstrap"} {
		t.Run(scenario, func(t *testing.T) {
			m := existingClusterFixture(t)
			data := filepath.Join(m.profile, "cluster", "pgdata")
			want := error(nil)
			switch scenario {
			case "major mismatch":
				if err := os.WriteFile(filepath.Join(data, "PG_VERSION"), []byte("17\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				want = ErrVersion
			case "authentication changed":
				if err := os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte("local all all trust\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				want = ErrPermission
			case "incomplete metadata":
				var meta clusterMetadata
				path := filepath.Join(m.profile, "cluster", "cluster.json")
				if err := readPrivateJSON(path, &meta); err != nil {
					t.Fatal(err)
				}
				meta.Complete = false
				if err := writePrivateJSON(path, meta); err != nil {
					t.Fatal(err)
				}
				want = ErrIncomplete
			case "incomplete bootstrap":
				if err := os.Rename(filepath.Join(m.profile, "cluster"), filepath.Join(m.profile, ".bootstrap")); err != nil {
					t.Fatal(err)
				}
				data = filepath.Join(m.profile, ".bootstrap", "pgdata")
				want = ErrIncomplete
			}
			err := m.prepareCluster(context.Background())
			if !errors.Is(err, want) {
				t.Fatalf("prepare = %v, want %v", err, want)
			}
			marker, err := os.ReadFile(filepath.Join(data, "marker"))
			if err != nil || string(marker) != "preserve" || m.process != nil {
				t.Fatal("existing data was touched or a process started")
			}
		})
	}
}

func TestPrivateSocketIsShortAndValidated(t *testing.T) {
	socket, err := privateSocket()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Remove(socket) })
	if err := validateSocket(socket); err != nil {
		t.Fatal(err)
	}
	if len([]byte(filepath.Join(socket, ".s.PGSQL.5432")))+1 > 104 {
		t.Fatal("socket exceeds Darwin sockaddr_un")
	}
	if err := os.Chmod(socket, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := validateSocket(socket); !errors.Is(err, ErrOrphan) {
		t.Fatal("public socket directory accepted")
	}
}

func TestUnverifiedLiveProcessIsUntouched(t *testing.T) {
	m := existingClusterFixture(t)
	m.data = filepath.Join(m.profile, "cluster", "pgdata")
	pidFile := filepath.Join(m.data, "postmaster.pid")
	pid := []byte(fmt.Sprintf("%d\n", os.Getpid()))
	if err := os.WriteFile(pidFile, pid, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.recoverServer(context.Background()); !errors.Is(err, ErrOrphan) {
		t.Fatalf("unverified process accepted: %v", err)
	}
	if err := m.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(pidFile)
	if err != nil || string(got) != string(pid) {
		t.Fatal("unknown PID file changed")
	}
}
