package localdb

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/lib/pq"
)

const (
	adminRole = "ffuuzz_admin"
	appRole   = "ffuuzz_app"
	appDB     = "ffuuzz"
)

type ownedProcess struct {
	command        *exec.Cmd
	done           chan struct{}
	err            error // Published by closing done.
	initialization bool
}

func (p *ownedProcess) exited() bool {
	select {
	case <-p.done:
		return true
	default:
		return false
	}
}

func processEnvironment(profile string) []string {
	return []string{"PATH=/usr/bin:/bin", "HOME=" + profile, "LANG=C", "LC_ALL=C", "TZ=UTC"}
}

func (m *Manager) program(name string) string {
	return filepath.Join(m.bundle, "MacOS", "pg", name)
}

// Direct children retain a Wait handle. Startup context never owns their lifetime.
func (m *Manager) spawn(program string, args []string, initialization bool) error {
	if m.process != nil {
		return ErrUnavailable
	}
	command := exec.Command(program, args...)
	command.Dir, command.Env = m.profile, processEnvironment(m.profile)
	command.SysProcAttr = processGroup(nil)
	// SQL/bootstrap diagnostics can contain private material; only Code crosses the API.
	command.Stdout, command.Stderr = io.Discard, io.Discard
	if err := command.Start(); err != nil {
		return ErrUnavailable
	}
	process := &ownedProcess{command: command, done: make(chan struct{}), initialization: initialization}
	m.process = process
	go func() {
		process.err = command.Wait()
		close(process.done)
	}()
	return nil
}

func (m *Manager) waitTool(ctx context.Context) error {
	process := m.process
	select {
	case <-process.done:
		m.process = nil
		if process.err != nil {
			return ErrIncomplete
		}
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Manager) stopProcess(ctx context.Context) error {
	process := m.process
	if process == nil {
		return nil
	}
	if !process.exited() {
		var err error
		if process.initialization {
			err = stopInitialization(process.command.Process.Pid)
		} else {
			// SIGINT is PostgreSQL fast shutdown, not an immediate crash.
			err = process.command.Process.Signal(os.Interrupt)
		}
		if err != nil && !errors.Is(err, os.ErrProcessDone) && !process.exited() {
			return ErrUnavailable
		}
	}
	select {
	case <-process.done:
		if !process.initialization {
			if process.err != nil {
				return ErrUnavailable
			}
			if err := m.verifyStoppedCluster(ctx, m.data, m.cluster.SystemIdentifier); err != nil {
				return err
			}
		}
		m.process = nil
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *Manager) startServer(ctx context.Context, cluster clusterMetadata, data, recordDir string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	socket, err := privateSocket()
	if err != nil {
		return err
	}
	m.socket, m.data = socket, data
	nonce, err := randomToken()
	if err != nil {
		return err
	}
	record := &launchRecord{
		Schema: 1, ProfileID: cluster.ProfileID, Nonce: nonce, DataDir: data,
		SocketDir: socket, Version: m.manifest.Version,
		PostgresHash: m.manifest.Files["MacOS/pg/postgres"],
	}
	m.launch = record
	// The intent survives a crash between process start and recording its birth time.
	if err := writePrivateJSON(filepath.Join(recordDir, "launch.json"), record); err != nil {
		return err
	}
	args := []string{"-D", data,
		"-c", "listen_addresses=", "-c", "unix_socket_directories=" + socket,
		"-c", "unix_socket_permissions=0700", "-c", "port=5432",
		"-c", "cluster_name=" + clusterName(record),
		"-c", "dynamic_library_path=" + filepath.Join(m.bundle, "Frameworks", "postgresql"),
		"-c", "timezone=UTC", "-c", "fsync=on", "-c", "full_page_writes=on", "-c", "synchronous_commit=on",
		"-c", "logging_collector=off", "-c", "log_statement=none", "-c", "log_min_error_statement=panic",
		"-c", "log_parameter_max_length=0", "-c", "log_parameter_max_length_on_error=0"}
	if err := m.spawn(m.program("postgres"), args, false); err != nil {
		return err
	}
	record.PID = m.process.command.Process.Pid
	birth, alive, err := processBirth(record.PID)
	if err != nil || !alive {
		return ErrUnavailable
	}
	record.StartMicros = birth
	if err := writePrivateJSON(filepath.Join(recordDir, "launch.json"), record); err != nil {
		return err
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if m.process.exited() {
			return ErrUnavailable
		}
		probe, cancel := context.WithTimeout(ctx, time.Second)
		err := m.verifyServer(probe, cluster, data, socket, record)
		cancel()
		if err == nil {
			return nil
		}
		if errors.Is(err, ErrVersion) || errors.Is(err, ErrOrphan) {
			return err
		}
		timer := time.NewTimer(50 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// Fixed driver configuration bypasses PG* environment, personal services and passfiles.
func managerConnection(cluster clusterMetadata, socket, database string) (*sql.DB, error) {
	connector, err := pq.NewConnectorConfig(pq.Config{
		Host: socket, Port: 5432, Database: database, User: adminRole, Password: cluster.AdminPassword,
		Passfile: "/dev/null", SSLMode: pq.SSLModeDisable, ConnectTimeout: time.Second,
		ClientEncoding: "UTF8", Datestyle: "ISO, MDY", ApplicationName: "ffuuzz-localdb",
		TargetSessionAttrs: pq.TargetSessionAttrsAny,
		MinProtocolVersion: "3.0", MaxProtocolVersion: "3.0",
	})
	if err != nil {
		return nil, ErrUnavailable
	}
	databasePool := sql.OpenDB(connector)
	databasePool.SetMaxOpenConns(1)
	return databasePool, nil
}

func applicationDSN(cluster clusterMetadata, socket string) string {
	// pq's URL parser drops empty values, so keyword syntax is necessary to
	// explicitly clear inherited services, options and certificate paths.
	settings := [][2]string{
		{"user", appRole}, {"password", cluster.AppPassword}, {"dbname", appDB},
		{"host", socket}, {"port", "5432"}, {"sslmode", "disable"},
		{"connect_timeout", "5"}, {"passfile", "/dev/null"}, {"options", ""},
		{"service", ""}, {"sslcert", ""}, {"sslkey", ""}, {"sslrootcert", ""},
		{"application_name", "ffuuzz"}, {"client_encoding", "UTF8"},
		{"datestyle", "ISO, MDY"}, {"target_session_attrs", "any"}, {"load_balance_hosts", "disable"},
		{"sslnegotiation", "postgres"}, {"min_protocol_version", "3.0"}, {"max_protocol_version", "3.0"},
	}
	escape := strings.NewReplacer(`\`, `\\`, `'`, `\'`)
	parts := make([]string, 0, len(settings))
	for _, setting := range settings {
		parts = append(parts, setting[0]+"='"+escape.Replace(setting[1])+"'")
	}
	return strings.Join(parts, " ")
}

// pq reads PG* before applying the URI. Its inherited hostaddr/multihost values
// cannot be cleared by a URI; refuse those configurations before creating data.
// Internal bootstrap connections use an explicit pq.Config and never read PG*.
func validateApplicationEnvironment() error {
	const socket = "/private/tmp/ffuuzz-pg-preflight"
	config, err := pq.NewConfig(applicationDSN(clusterMetadata{AppPassword: "preflight"}, socket))
	if err != nil || config.Host != socket || config.Hostaddr.IsValid() || len(config.Multi) != 0 || len(config.Runtime) != 0 {
		return ErrConfig
	}
	return nil
}

func clusterName(record *launchRecord) string {
	if record == nil || !privateToken.MatchString(record.Nonce) {
		return ""
	}
	return "ffuuzz-" + record.Nonce[:32]
}

func (m *Manager) verifyServer(ctx context.Context, cluster clusterMetadata, data, socket string, record *launchRecord) error {
	if clusterName(record) == "" || validateSocket(socket) != nil {
		return ErrOrphan
	}
	connection, err := managerConnection(cluster, socket, "postgres")
	if err != nil {
		return err
	}
	defer func() { _ = connection.Close() }()
	var identifier, directory, name, addresses, sockets string
	var version int
	err = connection.QueryRowContext(ctx, "SELECT system_identifier::text,current_setting('data_directory'),current_setting('server_version_num')::int,current_setting('cluster_name'),current_setting('listen_addresses'),current_setting('unix_socket_directories') FROM pg_control_system()").
		Scan(&identifier, &directory, &version, &name, &addresses, &sockets)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUnavailable
	}
	if version != m.manifest.serverVersion() {
		return ErrVersion
	}
	if !systemIdentifier.MatchString(identifier) || directory != data || name != clusterName(record) || addresses != "" || sockets != socket {
		return ErrOrphan
	}
	if cluster.SystemIdentifier != "" && identifier != cluster.SystemIdentifier {
		return ErrOrphan
	}
	return nil
}

// An orphan is adopted only with the same authenticated cluster and recorded process birth.
func (m *Manager) recoverServer(ctx context.Context) error {
	recordPath := filepath.Join(m.profile, "cluster", "launch.json")
	var record launchRecord
	err := readPrivateJSON(recordPath, &record)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return ErrOrphan
	}
	pidData, pidErr := os.ReadFile(filepath.Join(m.data, "postmaster.pid"))
	if pidErr != nil && !errors.Is(pidErr, os.ErrNotExist) {
		return ErrOrphan
	}
	pid := 0
	if pidErr == nil {
		if len(pidData) > 4096 {
			return ErrOrphan
		}
		pid, pidErr = strconv.Atoi(strings.SplitN(string(pidData), "\n", 2)[0])
		if pidErr != nil || pid < 2 {
			return ErrOrphan
		}
	}
	if pid == 0 {
		// A dead launch record is stale metadata; PostgreSQL owns its own PID cleanup.
		if err == nil && record.PID > 1 {
			_, alive, lookupErr := processBirth(record.PID)
			if lookupErr != nil || alive {
				return ErrOrphan
			}
		}
		return nil
	}
	birth, alive, lookupErr := processBirth(pid)
	if lookupErr != nil {
		return ErrOrphan
	}
	if !alive {
		return nil
	}
	if err != nil || record.Schema != 1 || record.ProfileID != m.cluster.ProfileID ||
		!privateToken.MatchString(record.Nonce) || record.PID != pid || record.StartMicros != birth ||
		record.DataDir != m.data || record.Version != m.manifest.Version ||
		record.PostgresHash != m.manifest.Files["MacOS/pg/postgres"] {
		return ErrOrphan
	}
	if err := m.verifyServer(ctx, m.cluster, m.data, record.SocketDir, &record); err != nil {
		return ErrOrphan
	}
	m.adopted, m.launch, m.socket = &record, &record, record.SocketDir
	return nil
}

func (m *Manager) stopAdopted(ctx context.Context) error {
	record := m.adopted
	birth, alive, err := processBirth(record.PID)
	if err != nil {
		return ErrOrphan
	}
	if !alive {
		if err := m.verifyStoppedCluster(ctx, m.data, m.cluster.SystemIdentifier); err != nil {
			return err
		}
		m.adopted = nil
		return nil
	}
	if birth != record.StartMicros || m.verifyServer(ctx, m.cluster, m.data, record.SocketDir, record) != nil {
		return ErrOrphan
	}
	command := exec.CommandContext(ctx, m.program("pg_ctl"), "stop", "-D", record.DataDir, "-m", "fast", "-w", "-t", "10")
	command.Env, command.Dir = processEnvironment(m.profile), m.profile
	command.Stdout, command.Stderr = io.Discard, io.Discard
	if err := command.Run(); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return ErrUnavailable
	}
	for {
		current, alive, err := processBirth(record.PID)
		if err != nil {
			return ErrOrphan
		}
		if !alive || current != record.StartMicros {
			if err := m.verifyStoppedCluster(ctx, m.data, m.cluster.SystemIdentifier); err != nil {
				return err
			}
			m.adopted = nil
			return nil
		}
		timer := time.NewTimer(25 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (m *Manager) clearLaunch() error {
	if m.launch != nil {
		path := filepath.Join(filepath.Dir(m.launch.DataDir), "launch.json")
		var current launchRecord
		err := readPrivateJSON(path, &current)
		if err == nil {
			if current.ProfileID != m.launch.ProfileID || current.Nonce != m.launch.Nonce {
				return ErrOrphan
			}
			if err := os.Remove(path); err != nil {
				return ErrPermission
			}
			if err := syncDirectory(filepath.Dir(path)); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return ErrPermission
		}
	}
	if m.socket != "" {
		if err := validateSocket(m.socket); err != nil {
			return err
		}
		if err := os.Remove(m.socket); err != nil {
			return ErrPermission
		}
	}
	m.launch, m.socket = nil, ""
	return nil
}
