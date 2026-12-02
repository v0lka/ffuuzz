package localdb

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type clusterMetadata struct {
	Schema           int    `json:"schema"`
	ProfileID        string `json:"profile_id"`
	Major            int    `json:"major"`
	InitializedWith  string `json:"initialized_with"`
	SystemIdentifier string `json:"system_identifier"`
	AdminPassword    string `json:"admin_password"`
	AppPassword      string `json:"application_password"`
	Complete         bool   `json:"complete"`
}

type launchRecord struct {
	Schema       int    `json:"schema"`
	ProfileID    string `json:"profile_id"`
	Nonce        string `json:"nonce"`
	DataDir      string `json:"data_directory"`
	SocketDir    string `json:"socket_directory"`
	Version      string `json:"version"`
	PostgresHash string `json:"postgres_sha256"`
	PID          int    `json:"pid"`
	StartMicros  int64  `json:"start_micros"`
}

var privateToken = regexp.MustCompile(`^[a-f0-9]{64}$`)
var systemIdentifier = regexp.MustCompile(`^[1-9][0-9]{0,23}$`)

func randomToken() (string, error) {
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		return "", ErrUnavailable
	}
	return hex.EncodeToString(token[:]), nil
}

func privateProfile(path string) (string, error) {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return "", filesystemError(err)
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 || !ownedByAccount(info) {
		return "", ErrPermission
	}
	canonical, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", ErrPermission
	}
	return canonical, nil
}

func readPrivateJSON(path string, value any) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || !ownedByAccount(info) || info.Size() > 64<<10 {
		return ErrPermission
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return ErrPermission
	}
	decoder := json.NewDecoder(strings.NewReader(string(data)))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(value); err != nil {
		return ErrIncomplete
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return ErrIncomplete
	}
	return nil
}

// Private metadata is published atomically and synced before it becomes authoritative.
func writePrivateJSON(path string, value any) error {
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 || !ownedByAccount(info) {
			return ErrPermission
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return ErrPermission
	}
	data, err := json.Marshal(value)
	if err != nil {
		return ErrIncomplete
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".metadata-")
	if err != nil {
		return filesystemError(err)
	}
	temporary := f.Name()
	defer func() { _ = os.Remove(temporary) }()
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil || closeErr != nil {
		return filesystemError(errors.Join(err, closeErr))
	}
	if err := os.Rename(temporary, path); err != nil {
		return filesystemError(err)
	}
	return syncDirectory(filepath.Dir(path))
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return ErrPermission
	}
	defer func() { _ = directory.Close() }()
	if err := directory.Sync(); err != nil {
		return filesystemError(err)
	}
	return nil
}

func validCluster(meta clusterMetadata) bool {
	return meta.Schema == 1 && meta.Major == 16 && meta.Complete &&
		privateToken.MatchString(meta.ProfileID) && privateToken.MatchString(meta.AdminPassword) &&
		privateToken.MatchString(meta.AppPassword) && systemIdentifier.MatchString(meta.SystemIdentifier) &&
		runtimeVersion.MatchString(meta.InitializedWith)
}

func privateSocket() (string, error) {
	// macOS TMPDIR can already exceed sockaddr_un; use a short private child instead.
	path, err := os.MkdirTemp("/tmp", "ffuuzz-pg-")
	if err != nil {
		return "", ErrPermission
	}
	canonical, err := privateProfile(path)
	if err != nil {
		_ = os.Remove(path)
		return "", err
	}
	if len([]byte(filepath.Join(canonical, ".s.PGSQL.5432")))+1 > 104 {
		_ = os.Remove(canonical)
		return "", ErrConfig
	}
	return canonical, nil
}

func validateSocket(path string) error {
	if !filepath.IsAbs(path) || !strings.HasPrefix(filepath.Base(path), "ffuuzz-pg-") ||
		len([]byte(filepath.Join(path, ".s.PGSQL.5432")))+1 > 104 {
		return ErrOrphan
	}
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 || !ownedByAccount(info) {
		return ErrOrphan
	}
	canonical, err := filepath.EvalSymlinks(path)
	temporary, tempErr := filepath.EvalSymlinks("/tmp")
	if err != nil || tempErr != nil || canonical != path || filepath.Dir(path) != temporary {
		return ErrOrphan
	}
	return nil
}
