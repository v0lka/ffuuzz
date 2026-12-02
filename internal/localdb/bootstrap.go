package localdb

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/lib/pq"
)

const authentication = "local all ffuuzz_admin scram-sha-256\nlocal ffuuzz ffuuzz_app scram-sha-256\nlocal all all reject\nhost all all 0.0.0.0/0 reject\nhost all all ::/0 reject\n"

func (m *Manager) prepareCluster(ctx context.Context) error {
	clusterDir := filepath.Join(m.profile, "cluster")
	stage := filepath.Join(m.profile, ".bootstrap")
	if info, err := os.Lstat(clusterDir); err == nil {
		if !info.IsDir() || info.Mode().Perm() != 0o700 || !ownedByAccount(info) {
			return ErrPermission
		}
		if err := readPrivateJSON(filepath.Join(clusterDir, "cluster.json"), &m.cluster); err != nil {
			return ErrIncomplete
		}
		if m.cluster.Major != m.manifest.Major {
			return ErrVersion
		}
		if !validCluster(m.cluster) {
			return ErrIncomplete
		}
		data := filepath.Join(clusterDir, "pgdata")
		info, err := os.Lstat(data)
		if err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 || !ownedByAccount(info) {
			return ErrPermission
		}
		version, err := os.ReadFile(filepath.Join(data, "PG_VERSION"))
		if err != nil || strings.TrimSpace(string(version)) != strconv.Itoa(m.manifest.Major) {
			return ErrVersion
		}
		hba, err := os.ReadFile(filepath.Join(data, "pg_hba.conf"))
		if err != nil || string(hba) != authentication {
			return ErrPermission
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return ErrPermission
	}
	// Unknown or interrupted bootstrap directories are preserved, never initialized over.
	for _, path := range []string{stage, filepath.Join(m.profile, "PG_VERSION"), filepath.Join(m.profile, "pgdata")} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			return ErrIncomplete
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Mkdir(stage, 0o700); err != nil {
		return ErrPermission
	}
	meta := clusterMetadata{Schema: 1, Major: m.manifest.Major, InitializedWith: m.manifest.Version}
	var err error
	if meta.ProfileID, err = randomToken(); err != nil {
		return err
	}
	if meta.AdminPassword, err = randomToken(); err != nil {
		return err
	}
	if meta.AppPassword, err = randomToken(); err != nil {
		return err
	}
	m.cluster = meta
	if err := writePrivateJSON(filepath.Join(stage, "cluster.json"), meta); err != nil {
		return err
	}
	passwordFile := filepath.Join(stage, "init.password")
	if err := writeNewPrivateFile(passwordFile, []byte(meta.AdminPassword+"\n")); err != nil {
		return err
	}
	data := filepath.Join(stage, "pgdata")
	args := []string{"-D", data, "-L", filepath.Join(m.bundle, "Resources", "postgresql"),
		"--username=" + adminRole, "--pwfile=" + passwordFile, "--auth-local=scram-sha-256",
		"--auth-host=scram-sha-256", "--encoding=UTF8", "--locale=C", "--no-instructions"}
	if err := m.spawn(m.program("initdb"), args, true); err != nil {
		return err
	}
	if err := m.waitTool(ctx); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(data, "pg_hba.conf"), []byte(authentication), 0o600); err != nil {
		return ErrPermission
	}
	if err := os.Remove(passwordFile); err != nil {
		return ErrPermission
	}
	// Pin the stopped initdb identity before a postmaster can be started. This
	// also lets Close attest clean shutdown when startup is canceled mid-bootstrap.
	meta.SystemIdentifier, err = m.stoppedClusterIdentifier(ctx, data)
	if err != nil {
		return err
	}
	if err := writePrivateJSON(filepath.Join(stage, "cluster.json"), meta); err != nil {
		return err
	}
	m.cluster = meta
	if err := m.startServer(ctx, meta, data, stage); err != nil {
		return err
	}
	connection, err := managerConnection(meta, m.socket, "postgres")
	if err != nil {
		return err
	}
	defer func() { _ = connection.Close() }()
	// Only the bootstrap account is superuser; application migrations own their database.
	if _, err := connection.ExecContext(ctx, "CREATE ROLE "+appRole+" LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOREPLICATION PASSWORD "+pq.QuoteLiteral(meta.AppPassword)); err != nil {
		return startupError(ctx, err)
	}
	if _, err := connection.ExecContext(ctx, "CREATE DATABASE "+appDB+" OWNER "+appRole+" TEMPLATE template0"); err != nil {
		return startupError(ctx, err)
	}
	if err := connection.Close(); err != nil {
		return ErrUnavailable
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := m.stopProcess(ctx); err != nil {
		return err
	}
	if err := m.clearLaunch(); err != nil {
		return err
	}
	meta.Complete = true
	if !validCluster(meta) {
		return ErrIncomplete
	}
	if err := writePrivateJSON(filepath.Join(stage, "cluster.json"), meta); err != nil {
		return err
	}
	version, err := os.ReadFile(filepath.Join(data, "PG_VERSION"))
	if err != nil || strings.TrimSpace(string(version)) != strconv.Itoa(meta.Major) {
		return ErrVersion
	}
	// Both data and metadata move together only after PostgreSQL acknowledged shutdown.
	if err := os.Rename(stage, clusterDir); err != nil {
		return ErrPermission
	}
	if err := syncDirectory(m.profile); err != nil {
		return err
	}
	m.cluster = meta
	return nil
}

func (m *Manager) verifyStoppedCluster(ctx context.Context, data, identifier string) error {
	if !systemIdentifier.MatchString(identifier) {
		return ErrIncomplete
	}
	actual, err := m.stoppedClusterIdentifier(ctx, data)
	if err != nil {
		return err
	}
	if actual != identifier {
		return ErrOrphan
	}
	return nil
}

func (m *Manager) stoppedClusterIdentifier(ctx context.Context, data string) (string, error) {
	command := exec.CommandContext(ctx, m.program("pg_controldata"), "-D", data)
	command.Env = processEnvironment(m.profile)
	var output bytes.Buffer
	command.Stdout = &output
	if err := command.Run(); err != nil {
		return "", startupError(ctx, err)
	}
	fields := make(map[string]string)
	if output.Len() > 64<<10 {
		return "", ErrIncomplete
	}
	for _, line := range strings.Split(output.String(), "\n") {
		key, value, exists := strings.Cut(line, ":")
		if exists {
			fields[strings.TrimSpace(key)] = strings.TrimSpace(value)
		}
	}
	if !systemIdentifier.MatchString(fields["Database system identifier"]) || fields["Database cluster state"] != "shut down" {
		return "", ErrIncomplete
	}
	return fields["Database system identifier"], nil
}

func writeNewPrivateFile(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return filesystemError(err)
	}
	_, err = f.Write(data)
	if err == nil {
		err = f.Sync()
	}
	closeErr := f.Close()
	if err != nil {
		return filesystemError(err)
	}
	if closeErr != nil {
		return filesystemError(closeErr)
	}
	return syncDirectory(filepath.Dir(path))
}

func startupError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	var cause *pq.Error
	if errors.As(err, &cause) && cause.Code == "53100" {
		return ErrDiskFull
	}
	return ErrUnavailable
}
