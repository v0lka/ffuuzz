package browsercapture

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"ffuuzz/internal/browserinstall"
)

func TestChromeOwnedProcessStop(t *testing.T) {
	process, err := startOwnedChrome("/bin/sleep", []string{"30"}, browserinstall.Environment(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = process.Stop(context.Background()) }()
	if process.Exited() {
		t.Fatal("live process reported exited")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := process.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-process.Done():
	default:
		t.Fatal("main process not reaped")
	}
	if !process.Exited() {
		t.Fatal("private group not confirmed gone")
	}
	if err := process.Stop(ctx); err != nil {
		t.Fatal("repeat stop", err)
	}
}

func TestChromeRetainsProfileWhileOwnedGroupHasHelper(t *testing.T) {
	process, err := startOwnedChrome("/bin/sleep", []string{"30"}, browserinstall.Environment(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := process.(*chromeProcess)
	defer func() { _ = process.Stop(context.Background()) }()
	helper := exec.Command("/bin/sleep", "30")
	helper.Env = browserinstall.Environment()
	helper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: p.command.Process.Pid}
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = helper.Process.Kill(); _ = helper.Wait() }()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := process.Stop(ctx); err == nil {
		t.Fatal("helper lifetime claimed completed")
	}
	if process.Exited() {
		t.Fatal("live group permits profile removal")
	}
	// The test owns this separate helper handle. Production never discovers or
	// signals helpers by process name, executable path, profile text, or PID list.
	if err := helper.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = helper.Wait()
	if !process.Exited() {
		t.Fatal("reaped group still reported live")
	}
}

// An ordinary helper exit may lag behind the main browser's Wait acknowledgement.
func TestChromeStopJoinsExitingHelper(t *testing.T) {
	process, err := startOwnedChrome("/bin/sleep", []string{"30"}, browserinstall.Environment(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	p := process.(*chromeProcess)
	defer func() { _ = p.Stop(context.Background()) }()
	helper := exec.Command("/bin/sleep", "30")
	helper.Env = browserinstall.Environment()
	helper.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pgid: p.command.Process.Pid}
	if err := helper.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = helper.Process.Kill(); _ = helper.Wait() }()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	stopped := make(chan error, 1)
	go func() { stopped <- p.Stop(ctx) }()
	select {
	case <-p.Done():
	case <-ctx.Done():
		t.Fatal("main browser did not exit")
	}
	select {
	case err := <-stopped:
		t.Fatal("Stop settled before the owned helper could drain", err)
	case <-time.After(50 * time.Millisecond):
	}
	if err := helper.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = helper.Wait()
	if err := <-stopped; err != nil || !p.Exited() {
		t.Fatal("drained helper was reported as an unknown exit", err)
	}
}

func TestChromeStopTimeoutRetainsOwnershipUntilKillAndWait(t *testing.T) {
	profile := t.TempDir()
	process, err := startOwnedChrome("/bin/sh", []string{"-c", "trap '' TERM; echo ready > ready; exec /bin/sleep 30"}, browserinstall.Environment(), profile)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = process.Stop(context.Background()) }()
	deadline := time.Now().Add(time.Second)
	for {
		if _, err := os.Stat(filepath.Join(profile, "ready")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("private helper did not initialize")
		}
		time.Sleep(5 * time.Millisecond)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := process.Stop(ctx); err != context.DeadlineExceeded {
		t.Fatal("observer timeout not preserved", err)
	}
	if process.Exited() {
		t.Fatal("timed-out observer claimed process exited")
	}
	select {
	case <-process.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("bounded original-handle kill did not complete")
	}
	if !process.Exited() {
		t.Fatal("killed process not reaped")
	}
	if err := process.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestChromeProcessReportsNonzeroExit(t *testing.T) {
	process, err := startOwnedChrome("/bin/sh", []string{"-c", "exit 7"}, browserinstall.Environment(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = process.Stop(context.Background()) }()
	select {
	case <-process.Done():
	case <-time.After(time.Second):
		t.Fatal("private helper did not exit")
	}
	exit, ok := process.Err().(*exec.ExitError)
	if !ok || exit.ExitCode() != 7 {
		t.Fatal("lost process exit status", process.Err())
	}
	if !process.Exited() {
		t.Fatal("exited private process group still present")
	}
}
